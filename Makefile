# Include toolbox tasks
include ./.toolbox.mk

lint: tb.golangci-lint
	$(TB_GOLANGCI_LINT) run --fix

tidy:
	go mod tidy

test: tidy lint
	go test ./...  -coverprofile=coverage.out
	go tool cover -func=coverage.out

# build the current sources, used to record the docs
build:
	go build -o $(CURDIR)/bin/kube-metrics .

# run vhs from devbox with the locally built kube-metrics first on the PATH.
# The recorded shell gets an empty HOME and no prompt variables, so no personal shell setup
# (starship, bashrc, inputrc, ...) is loaded and the recordings look the same for everyone.
VHS_HOME   = $(CURDIR)/bin/vhs-home
KUBECONFIG ?= $(HOME)/.kube/config
vhs = mkdir -p $(VHS_HOME) && touch $(VHS_HOME)/.hushlogin $(VHS_HOME)/.sudo_as_admin_successful && devbox run -- sh -c 'env \
	-u PROMPT_COMMAND -u BASH_ENV -u ENV -u PS1 \
	-u STARSHIP_SHELL -u STARSHIP_SESSION_KEY -u STARSHIP_CONFIG \
	HOME="$(VHS_HOME)" \
	XDG_CACHE_HOME="$(HOME)/.cache" \
	KUBECONFIG="$(KUBECONFIG)" \
	PATH="$(CURDIR)/bin:$$PATH" \
	vhs $(1)'

# record all docs
vhs: vhs-pod vhs-node

vhs-pod: build
	kubectl apply -f docs/PodMemoryLoadDemo.yaml
	kubectl wait --for=condition=ready pod two-container-memory-demo -n default --timeout=60s
	@for i in $$(seq 1 20); do \
		kubectl get podmetrics.metrics.k8s.io -n default two-container-memory-demo >/dev/null 2>&1 && exit 0; \
		sleep 1; \
	done; \
	kubectl get podmetrics.metrics.k8s.io -n default two-container-memory-demo
	$(call vhs,docs/pod.tape)
	kubectl delete -f docs/PodMemoryLoadDemo.yaml --force --ignore-not-found

vhs-node: build
	kubectl apply -f docs/PodMemoryLoadDemo.yaml
	kubectl wait --for=condition=ready pod two-container-memory-demo -n default --timeout=60s
	$(call vhs,docs/node.tape)
	kubectl delete -f docs/PodMemoryLoadDemo.yaml --force --ignore-not-found

release: tb.semver tb.goreleaser tb.syft
	@version=$$($(TB_LOCALBIN)/semver); \
	git tag -s $$version -m"Release $$version"
	PATH=$(TB_LOCALBIN):$${PATH} $(TB_GORELEASER) --clean --parallelism 2

test-release: tb.goreleaser tb.syft
	PATH=$(TB_LOCALBIN):$${PATH} $(TB_GORELEASER) --skip=publish --snapshot --clean --parallelism 2


# Kube Metrics

Live CPU and memory charts of pods and nodes in the terminal, based on metrics.k8s.io/v1beta1.

## Pod

```bash
kube-metrics pod <pod-name>
kube-metrics pod -l app=my-app   # by label selector, a replaced pod is followed
kube-metrics pod                 # select a pod of the namespace from a list
```

Shows the containers of a pod with their usage, peak, requests and limits. The request and the limit are drawn as
lines in the charts. If the pod is not unique or can not be found, it can be selected from a filterable list.

[![pod.gif](docs/pod.gif)](docs/pod.gif)

## Node

```bash
kube-metrics node             # all nodes
kube-metrics node <node-name>
```

Shows the usage of the nodes compared to the allocatable resources and the requests of the pods.

[![node.gif](docs/node.gif)](docs/node.gif)

## Keys

| Key                   | Action                                                              |
|-----------------------|---------------------------------------------------------------------|
| `↑`/`k`, `↓`/`j`, tab | select the previous / next container or node                        |
| `g`, `G`              | select the first / last                                             |
| `enter`               | show the selected one full screen                                   |
| `esc`                 | back to the overview                                                |
| `space`               | pause / resume                                                      |
| `z`                   | scale the charts to the data or to the limit                        |
| `r`                   | reset the peak values                                               |
| `-`, `+`              | refresh faster / slower                                             |
| `?`                   | show all keys                                                       |
| `q`, `ctrl+c`         | quit                                                                |

Usage is colored by its share of the limit (pods) or the allocatable resources (nodes):
green below 70%, yellow below 90%, red above.

## Flags

| Flag              | Description                                                                         |
|-------------------|-------------------------------------------------------------------------------------|
| `-n, --namespace` | the namespace, default is the namespace of the kube context                         |
| `--context`       | the kubeconfig context to use                                                       |
| `--interval`      | the fetch interval, default `1s`; the metrics server usually only updates every 15s |
| `--container`     | (pod) only show this container                                                      |
| `-l, --selector`  | (pod) label selector to find the pod                                                |
| `--nfl`           | number format language, e.g. `de-CH`; default from `LC_ALL`, `LC_NUMERIC`, `LANG`   |

Shell completion for pods, nodes, namespaces, contexts and containers is available with
`kube-metrics completion <shell>`.

## Use as k9s Plugin

kube-metrics can be integrated as [k9s plugin](https://k9scli.io/topics/plugins/) with the following configuration in
`$XDG_CONFIG_HOME/k9s/plugins.yaml`.

```yaml
  kube-metrics:
    shortCut: m
    confirm: false
    description: "Metrics"
    scopes:
      - pods
      - nodes
    command: sh
    background: false
    args:
      - -c
      - |
        if [ -n "$NAMESPACE" ]; then
          kube-metrics pod --context $CONTEXT --namespace=$NAMESPACE $NAME
        else
          kube-metrics node --context $CONTEXT $NAME
        fi
```

## Installation

### Brew

```bash
# Add the tap
brew tap bakito/tap
brew trust bakito/tap

# install
brew install --cask kube-metrics
```

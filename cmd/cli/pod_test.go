package cli

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func testPod(name string, phase corev1.PodPhase) *corev1.Pod {
	pod := &corev1.Pod{
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: phase},
	}
	pod.Name = name
	pod.Namespace = "ns"
	pod.Labels = map[string]string{"app": "demo"}
	return pod
}

// podReader is a minimal client.Reader serving pods.
type podReader struct {
	pods []*corev1.Pod
}

func (r *podReader) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if target, ok := obj.(*corev1.Pod); ok {
		for _, p := range r.pods {
			if p.Name == key.Name && p.Namespace == key.Namespace {
				p.DeepCopyInto(target)
				return nil
			}
		}
	}
	return apierrors.NewNotFound(corev1.Resource("pods"), key.Name)
}

func (r *podReader) List(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
	target, ok := list.(*corev1.PodList)
	if !ok {
		return errors.New("unsupported list")
	}
	lo := &client.ListOptions{}
	lo.ApplyOptions(opts)
	for _, p := range r.pods {
		if p.Namespace == lo.Namespace && (lo.LabelSelector == nil || lo.LabelSelector.Matches(labels.Set(p.Labels))) {
			target.Items = append(target.Items, *p)
		}
	}
	return nil
}

func testClients(pods ...*corev1.Pod) *clients {
	return &clients{client: &podReader{pods: pods}, namespace: "ns", context: "ctx"}
}

func TestResolvePod(t *testing.T) {
	ctx := context.Background()
	c := testClients(testPod("a", corev1.PodRunning), testPod("b", corev1.PodRunning))
	sel := labels.SelectorFromSet(labels.Set{"app": "demo"})

	pod, err := resolvePod(ctx, c, "a", nil)
	if err != nil || pod.Name != "a" {
		t.Errorf("resolvePod(a) = %v, %v", pod, err)
	}
	pod, err = resolvePod(ctx, c, "b", sel)
	if err != nil || pod.Name != "b" {
		t.Errorf("resolvePod(b, selector) = %v, %v", pod, err)
	}

	// not unique: without a terminal the options are part of the error
	for _, tc := range []struct {
		name string
		sel  labels.Selector
	}{{name: "missing"}, {name: ""}, {name: "", sel: sel}, {name: "missing", sel: sel}} {
		_, err = resolvePod(ctx, c, tc.name, tc.sel)
		var re *resolveError
		if !errors.As(err, &re) || len(re.options) != 2 || re.options[0] != "a" {
			t.Errorf("resolvePod(%q, %v) error = %v, want the options a and b", tc.name, tc.sel, err)
		}
	}

	if _, err = resolvePod(ctx, c, "", labels.SelectorFromSet(labels.Set{"app": "other"})); err == nil {
		t.Error("expected an error without matching pods")
	}

	single := testClients(testPod("only", corev1.PodRunning))
	pod, err = resolvePod(ctx, single, "", sel)
	if err != nil || pod.Name != "only" {
		t.Errorf("resolvePod(selector) = %v, %v", pod, err)
	}
}

func TestPodSourceFollowsSelector(t *testing.T) {
	ctx := context.Background()
	c := testClients(testPod("new-pending", corev1.PodPending), testPod("new-running", corev1.PodRunning))
	sel := labels.SelectorFromSet(labels.Set{"app": "demo"})

	src := &podSource{c: c, podName: "gone", selector: sel}
	smp, err := src.Fetch(ctx)
	if src.podName != "new-running" {
		t.Errorf("podName = %q, want new-running", src.podName)
	}
	if len(smp.series) != 1 || smp.title[2] != "new-running" {
		t.Errorf("unexpected sample: %+v", smp)
	}
	// the pod is known, only its metrics are missing: not fatal
	if err == nil || smp.cpu != nil {
		t.Errorf("expected an error for the missing metrics, got %v", err)
	}

	src = &podSource{c: c, podName: "gone"}
	if _, err = src.Fetch(ctx); err == nil || src.podName != "gone" {
		t.Errorf("expected an error without selector, got %v", err)
	}
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const mebibyte = 1024 * 1024

var (
	containerName string
	selector      string
)

func init() {
	cmd := podCmd()
	rootCmd.AddCommand(cmd)

	addIntervalFlag(cmd)
	cmd.Flags().StringVar(&containerName, "container", "", "A container name to show")
	cmd.Flags().
		StringVarP(&selector, "selector", "l", "", "Selector (label query) to filter on, supports '=', '==', '!=', 'in', 'notin'.(e.g. -l key1=value1,key2=value2,key3 in (value3)). Matching objects must satisfy all of the specified label constraints.")
	_ = cmd.RegisterFlagCompletionFunc("container", completeContainers)
}

func podCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pod [<pod-name>]",
		Short: "Live pod metrics",
		Long: "Live metrics of the containers of a pod.\n" +
			"Without a pod name, or if the pod can not be identified, the pod can be selected from a list.",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completePods,
		RunE: func(_ *cobra.Command, args []string) error {
			podName := ""
			if len(args) > 0 {
				podName = args[0]
			}
			if err := validateInterval(); err != nil {
				return err
			}

			c, err := newClient()
			if err != nil {
				return err
			}

			return finish(runPodMetrics(c, podName))
		},
	}
}

// podSource provides the metrics of the containers of one pod.
type podSource struct {
	c        *clients
	podName  string
	selector labels.Selector // nil: none
}

func (*podSource) Kind() string     { return "Containers" }
func (*podSource) CapLabel() string { return "Limit" }

func (s *podSource) title() []string {
	return s.c.title(s.c.namespace, s.podName)
}

func (s *podSource) Fetch(ctx context.Context) (sample, error) {
	pod, err := s.currentPod(ctx)
	if err != nil {
		return sample{title: s.title()}, err
	}
	smp := sample{title: s.title(), series: podSeries(pod)}

	smp.cpu, smp.mem, err = getPodMetrics(ctx, s.c.client, s.c.namespace, s.podName)
	if isNotFound(err) {
		err = fmt.Errorf("no metrics available (yet) for pod %q", s.podName)
	}
	return smp, err
}

// currentPod reads the pod. If it is gone and a selector is known, another pod matching the selector is followed.
func (s *podSource) currentPod(ctx context.Context) (*corev1.Pod, error) {
	pod := &corev1.Pod{}
	err := s.c.client.Get(ctx, client.ObjectKey{Namespace: s.c.namespace, Name: s.podName}, pod)
	if err == nil || !isNotFound(err) || s.selector == nil {
		if isNotFound(err) {
			err = fmt.Errorf("pod %q not found", s.podName)
		}
		return pod, err
	}

	pods, err := listPods(ctx, s.c, s.selector)
	if err != nil {
		return nil, err
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("pod %q is gone, waiting for a pod matching selector %q", s.podName, s.selector)
	}
	next := &pods[0]
	for i := range pods {
		if pods[i].Status.Phase == corev1.PodRunning && pods[i].DeletionTimestamp == nil {
			next = &pods[i]
			break
		}
	}
	s.podName = next.Name
	return next, nil
}

func runPodMetrics(c *clients, podName string) error {
	// Verify that a metrics resource is available
	if err := verifyMetricsAvailable(c.discovery, "pods"); err != nil {
		return fmt.Errorf("metrics server is not available: %w", err)
	}

	var sel labels.Selector
	if selector != "" {
		var err error
		if sel, err = labels.Parse(selector); err != nil {
			return fmt.Errorf("invalid selector: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()

	pod, err := resolvePod(ctx, c, podName, sel)
	if err != nil {
		return err
	}

	series := podSeries(pod)
	if len(series) == 0 {
		var names []string
		for _, ct := range podContainers(pod) {
			names = append(names, ct.Name)
		}
		return &resolveError{
			err:     fmt.Errorf(`container %q not found in pod "%s/%s"`, containerName, c.namespace, pod.Name),
			options: names,
		}
	}

	src := &podSource{c: c, podName: pod.Name, selector: sel}
	return runMetrics(src, sample{title: src.title(), series: series})
}

// resolvePod finds the pod to show. If it is not unique, the user is asked to select one.
func resolvePod(ctx context.Context, c *clients, podName string, sel labels.Selector) (*corev1.Pod, error) {
	if podName != "" && sel == nil {
		pod := &corev1.Pod{}
		err := c.client.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: podName}, pod)
		if err == nil || !isNotFound(err) {
			return pod, err
		}
	}

	pods, err := listPods(ctx, c, sel)
	if err != nil {
		return nil, err
	}

	var reason string
	switch {
	case len(pods) == 0 && sel != nil:
		return nil, fmt.Errorf("no pods matching selector %q found in namespace %q", selector, c.namespace)
	case len(pods) == 0:
		return nil, fmt.Errorf("no pods found in namespace %q", c.namespace)
	case podName != "":
		for i := range pods {
			if pods[i].Name == podName {
				return &pods[i], nil
			}
		}
		reason = fmt.Sprintf("Pod %q not found in namespace %q", podName, c.namespace)
		if sel != nil {
			reason = fmt.Sprintf("Pod %q not found in pods matching selector %q", podName, selector)
		}
	case sel != nil && len(pods) == 1:
		return &pods[0], nil
	case sel != nil:
		reason = fmt.Sprintf("Multiple pods matching selector %q found in namespace %q", selector, c.namespace)
	default:
		reason = fmt.Sprintf("Pods in namespace %q", c.namespace)
	}

	names := make([]string, 0, len(pods))
	for _, p := range pods {
		names = append(names, p.Name)
	}
	name, err := choose(reason, names)
	if err != nil {
		return nil, err
	}
	for i := range pods {
		if pods[i].Name == name {
			return &pods[i], nil
		}
	}
	return nil, errors.New("no pod selected")
}

func listPods(ctx context.Context, c *clients, sel labels.Selector) ([]corev1.Pod, error) {
	opts := []client.ListOption{client.InNamespace(c.namespace)}
	if sel != nil {
		opts = append(opts, client.MatchingLabelsSelector{Selector: sel})
	}
	list := &corev1.PodList{}
	if err := c.client.List(ctx, list, opts...); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// podContainers returns the long-running containers of a pod: the containers and the sidecar init containers.
func podContainers(pod *corev1.Pod) []corev1.Container {
	containers := make([]corev1.Container, 0, len(pod.Spec.Containers))
	for _, c := range pod.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, c)
		}
	}
	return append(containers, pod.Spec.Containers...)
}

// podSeries returns the series of the selected containers of the pod.
func podSeries(pod *corev1.Pod) []series {
	statuses := make(map[string]corev1.ContainerStatus)
	for _, cs := range pod.Status.InitContainerStatuses {
		statuses[cs.Name] = cs
	}
	for _, cs := range pod.Status.ContainerStatuses {
		statuses[cs.Name] = cs
	}

	var result []series
	for _, c := range selectContainers(podContainers(pod)) {
		s := series{
			name:   c.Name,
			cpuCap: float64(c.Resources.Limits.Cpu().MilliValue()) / 1000,
			memCap: float64(c.Resources.Limits.Memory().Value()) / mebibyte,
			cpuReq: float64(c.Resources.Requests.Cpu().MilliValue()) / 1000,
			memReq: float64(c.Resources.Requests.Memory().Value()) / mebibyte,
		}
		if cs, ok := statuses[c.Name]; ok {
			s.status, s.level = containerStatus(cs)
		} else {
			s.status = string(pod.Status.Phase)
		}
		result = append(result, s)
	}
	return result
}

// containerStatus summarizes the state of a container, e.g. "Running · 3 restarts · last: OOMKilled".
func containerStatus(cs corev1.ContainerStatus) (string, int) {
	var parts []string
	level := levelOK
	switch {
	case cs.State.Running != nil:
		parts = append(parts, "Running")
	case cs.State.Waiting != nil:
		parts = append(parts, orDefault(cs.State.Waiting.Reason, "Waiting"))
		level = levelWarn
		if strings.Contains(cs.State.Waiting.Reason, "BackOff") || strings.HasPrefix(cs.State.Waiting.Reason, "Err") {
			level = levelCrit
		}
	case cs.State.Terminated != nil:
		parts = append(parts, orDefault(cs.State.Terminated.Reason, "Terminated"))
		level = levelWarn
		if cs.State.Terminated.ExitCode != 0 {
			level = levelCrit
		}
	}
	if cs.RestartCount > 0 {
		unit := "restarts"
		if cs.RestartCount == 1 {
			unit = "restart"
		}
		parts = append(parts, fmt.Sprintf("%d %s", cs.RestartCount, unit))
		level = max(level, levelWarn)
	}
	if t := cs.LastTerminationState.Terminated; t != nil && t.Reason != "" && t.Reason != "Completed" {
		parts = append(parts, "last: "+t.Reason)
		if t.Reason == "OOMKilled" {
			level = levelCrit
		}
	}
	return strings.Join(parts, " · "), level
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func getPodMetrics(ctx context.Context, apiReader client.Reader, namespace, podName string) (
	cpu, mem map[string]float64, err error,
) {
	metrics := &metricsv1beta1.PodMetrics{}
	err = apiReader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: podName}, metrics)
	if err != nil {
		return nil, nil, err
	}
	cpu = make(map[string]float64)
	mem = make(map[string]float64)

	for _, c := range metrics.Containers {
		cpuRl := c.Usage[corev1.ResourceCPU]
		cpu[c.Name] = float64(cpuRl.MilliValue()) / 1000
		memRl := c.Usage[corev1.ResourceMemory]
		mem[c.Name] = float64(memRl.Value()) / mebibyte
	}
	return cpu, mem, nil
}

func selectContainers(containers []corev1.Container) []corev1.Container {
	var filtered []corev1.Container
	for _, c := range containers {
		if containerName == "" || c.Name == containerName {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func completePods(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeNames(func(ctx context.Context, c *clients) ([]string, error) {
		pods, err := listPods(ctx, c, nil)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(pods))
		for _, p := range pods {
			names = append(names, p.Name)
		}
		return names, nil
	})
}

func completeContainers(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeNames(func(ctx context.Context, c *clients) ([]string, error) {
		pod := &corev1.Pod{}
		if err := c.client.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: args[0]}, pod); err != nil {
			return nil, err
		}
		var names []string
		for _, ct := range podContainers(pod) {
			names = append(names, ct.Name)
		}
		return names, nil
	})
}

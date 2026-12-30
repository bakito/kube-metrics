package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/fields"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// nodes and pod requests change rarely and are expensive to list, so they are refreshed less often.
	nodeRefreshInterval = 30 * time.Second

	nodeRoleLabelPrefix = "node-role.kubernetes.io/"
)

func init() {
	cmd := nodesCmd()
	rootCmd.AddCommand(cmd)
	addIntervalFlag(cmd)
}

func nodesCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "node [<node-name>]",
		Short:             "Live node metrics",
		Long:              "Live metrics of one node or, without a node name, of all nodes.",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeNodes,
		RunE: func(_ *cobra.Command, args []string) error {
			nodeName := ""
			if len(args) > 0 {
				nodeName = args[0]
			}
			if err := validateInterval(); err != nil {
				return err
			}
			c, err := newClient()
			if err != nil {
				return err
			}

			return finish(runNodeMetrics(c, nodeName))
		},
	}
}

// nodeSource provides the metrics of one or all nodes.
type nodeSource struct {
	c        *clients
	nodeName string // empty: all nodes

	nodes       []corev1.Node
	cpuReq      map[string]float64
	memReq      map[string]float64
	lastRefresh time.Time
}

func (*nodeSource) Kind() string     { return "Nodes" }
func (*nodeSource) CapLabel() string { return "Allocatable" }

func (s *nodeSource) title() []string {
	if s.nodeName != "" {
		return s.c.title("nodes", s.nodeName)
	}
	return s.c.title("nodes")
}

func (s *nodeSource) Fetch(ctx context.Context) (sample, error) {
	var refreshErr error
	if time.Since(s.lastRefresh) >= nodeRefreshInterval {
		refreshErr = s.refresh(ctx)
	}
	smp := sample{title: s.title(), series: s.series()}
	if len(s.nodes) == 0 && refreshErr != nil {
		return smp, refreshErr
	}

	var err error
	smp.cpu, smp.mem, err = getNodesMetrics(ctx, s.c.client, s.nodeName)
	if isNotFound(err) {
		err = fmt.Errorf("no metrics available (yet) for node %q", s.nodeName)
	}
	if err == nil {
		err = refreshErr
	}
	return smp, err
}

// refresh reads the nodes and the resource requests of their pods.
func (s *nodeSource) refresh(ctx context.Context) error {
	nodes, err := listNodes(ctx, s.c, s.nodeName)
	if err != nil {
		return err
	}
	s.nodes = nodes
	s.lastRefresh = time.Now()

	// the requests are optional, listing all pods might not be allowed
	if cpu, mem, err := getNodesRequests(ctx, s.c.client, s.nodeName); err == nil {
		s.cpuReq, s.memReq = cpu, mem
	}
	return nil
}

func (s *nodeSource) series() []series {
	result := make([]series, 0, len(s.nodes))
	for i := range s.nodes {
		n := &s.nodes[i]
		status, level := nodeStatus(n)
		result = append(result, series{
			name:   n.Name,
			cpuCap: float64(n.Status.Allocatable.Cpu().MilliValue()) / 1000,
			memCap: float64(n.Status.Allocatable.Memory().Value()) / mebibyte,
			cpuReq: s.cpuReq[n.Name],
			memReq: s.memReq[n.Name],
			status: status,
			level:  level,
		})
	}
	return result
}

// nodeStatus summarizes the state of a node, e.g. "Ready · control-plane".
func nodeStatus(n *corev1.Node) (string, int) {
	state, level := "NotReady", levelCrit
	var pressure []string
	for _, c := range n.Status.Conditions {
		switch {
		case c.Type == corev1.NodeReady:
			if c.Status == corev1.ConditionTrue {
				state, level = "Ready", levelOK
			}
		case c.Status == corev1.ConditionTrue:
			pressure = append(pressure, string(c.Type))
		}
	}
	parts := []string{state}
	if n.Spec.Unschedulable {
		parts = append(parts, "SchedulingDisabled")
		level = max(level, levelWarn)
	}
	if len(pressure) > 0 {
		parts = append(parts, pressure...)
		level = max(level, levelWarn)
	}

	var roles []string
	for l := range n.Labels {
		if role, ok := strings.CutPrefix(l, nodeRoleLabelPrefix); ok && role != "" {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return strings.Join(append(parts, roles...), " · "), level
}

func runNodeMetrics(c *clients, nodeName string) error {
	// Verify that a metrics resource is available
	if err := verifyMetricsAvailable(c.discovery, "nodes"); err != nil {
		return fmt.Errorf("metrics server is not available: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()

	nodes, err := listNodes(ctx, c, nodeName)
	if nodeName != "" && isNotFound(err) {
		// let the user select one of the existing nodes
		var all []corev1.Node
		if all, err = listNodes(ctx, c, ""); err != nil {
			return err
		}
		names := make([]string, 0, len(all))
		for _, n := range all {
			names = append(names, n.Name)
		}
		if nodeName, err = choose(fmt.Sprintf("Node %q not found", nodeName), names); err != nil {
			return err
		}
		nodes, err = listNodes(ctx, c, nodeName)
	}
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return errors.New("no nodes found")
	}

	src := &nodeSource{c: c, nodeName: nodeName, nodes: nodes}
	return runMetrics(src, sample{title: src.title(), series: src.series()})
}

// listNodes returns the node with the given name or all nodes.
func listNodes(ctx context.Context, c *clients, nodeName string) ([]corev1.Node, error) {
	if nodeName != "" {
		node := &corev1.Node{}
		if err := c.client.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
			return nil, err
		}
		return []corev1.Node{*node}, nil
	}
	list := &corev1.NodeList{}
	if err := c.client.List(ctx, list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

func getNodesMetrics(ctx context.Context, apiReader client.Reader, nodeName string) (
	cpu, mem map[string]float64, err error,
) {
	cpu = make(map[string]float64)
	mem = make(map[string]float64)
	if nodeName != "" {
		metrics := &metricsv1beta1.NodeMetrics{}
		err = apiReader.Get(ctx, client.ObjectKey{Name: nodeName}, metrics)
		if err != nil {
			return nil, nil, err
		}
		cpu[nodeName] = float64(metrics.Usage.Cpu().MilliValue()) / 1000
		mem[nodeName] = float64(metrics.Usage.Memory().Value()) / mebibyte
	} else {
		metricsList := &metricsv1beta1.NodeMetricsList{}
		err = apiReader.List(ctx, metricsList)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range metricsList.Items {
			cpu[m.Name] = float64(m.Usage.Cpu().MilliValue()) / 1000
			mem[m.Name] = float64(m.Usage.Memory().Value()) / mebibyte
		}
	}
	return cpu, mem, nil
}

// getNodesRequests sums the resource requests of the active pods by node.
func getNodesRequests(ctx context.Context, apiReader client.Reader, nodeName string) (
	cpu, mem map[string]float64, err error,
) {
	// let the server filter the pods that do not count
	sel := "status.phase!=" + string(corev1.PodSucceeded) + ",status.phase!=" + string(corev1.PodFailed)
	if nodeName != "" {
		sel += ",spec.nodeName=" + nodeName
	}
	fieldSelector, err := fields.ParseSelector(sel)
	if err != nil {
		return nil, nil, err
	}

	podList := &corev1.PodList{}
	err = apiReader.List(ctx, podList, client.MatchingFieldsSelector{Selector: fieldSelector})
	if err != nil {
		return nil, nil, err
	}
	cpu = make(map[string]float64)
	mem = make(map[string]float64)
	for _, pod := range podList.Items {
		if pod.Spec.NodeName == "" {
			continue
		}
		for _, container := range pod.Spec.Containers {
			cpu[pod.Spec.NodeName] += float64(container.Resources.Requests.Cpu().MilliValue()) / 1000
			mem[pod.Spec.NodeName] += float64(container.Resources.Requests.Memory().Value()) / mebibyte
		}
	}
	return cpu, mem, nil
}

func completeNodes(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeNames(func(ctx context.Context, c *clients) ([]string, error) {
		nodes, err := listNodes(ctx, c, "")
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(nodes))
		for _, n := range nodes {
			names = append(names, n.Name)
		}
		return names, nil
	})
}

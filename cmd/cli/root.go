package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/discovery"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bakito/kube-metrics/version"
)

const (
	completionTimeout = 5 * time.Second
	startupTimeout    = 30 * time.Second
)

var (
	scheme            = runtime.NewScheme()
	namespace         string
	kubeContext       string
	nbrFormatLanguage string
	interval          time.Duration

	// errAborted is returned when the user leaves a selection without choosing.
	errAborted = errors.New("aborted")

	// rootCmd represents the base command when called without any subcommands.
	rootCmd = &cobra.Command{
		Use:           "kube-metrics",
		Short:         "Live CPU and memory metrics of pods and nodes",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
)

func init() {
	rootCmd.SetOut(os.Stdout)
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(metricsv1beta1.AddToScheme(scheme))

	rootCmd.PersistentFlags().StringVarP(&namespace, "namespace", "n", "",
		"If present, the namespace scope for this CLI request. Otherwise the kube context namespace is used.")
	rootCmd.PersistentFlags().StringVar(&kubeContext, "context", "", "The name of the kubeconfig context to use")
	rootCmd.PersistentFlags().StringVar(&nbrFormatLanguage, "nfl", "",
		"The number format language to be used, e.g. en or de-CH. (default: from LC_ALL, LC_NUMERIC or LANG)")

	_ = rootCmd.RegisterFlagCompletionFunc("namespace", completeNamespaces)
	_ = rootCmd.RegisterFlagCompletionFunc("context", completeContexts)
}

// addIntervalFlag registers the shared interval flag.
func addIntervalFlag(cmd *cobra.Command) {
	cmd.Flags().DurationVar(&interval, "interval", time.Second,
		"The interval to fetch metrics, e.g. 2s or 500ms. "+
			"Note that the metrics server itself usually only updates every 15s.")
}

func validateInterval() error {
	if interval < 100*time.Millisecond {
		return fmt.Errorf("invalid interval %s: must be at least 100ms", interval)
	}
	return nil
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

// clients bundles the k8s access for one invocation.
type clients struct {
	client    client.Reader
	discovery *discovery.DiscoveryClient
	namespace string
	context   string
}

// get a k8s client and default namespace.
func newClient() (*clients, error) {
	cf := configFlags()
	loader := cf.ToRawKubeConfigLoader()

	c := &clients{namespace: namespace, context: kubeContext}
	if c.namespace == "" {
		if ns, _, err := loader.Namespace(); err == nil {
			c.namespace = ns
		}
	}
	if c.context == "" {
		if raw, err := loader.RawConfig(); err == nil {
			c.context = raw.CurrentContext
		}
	}

	config, err := cf.ToRESTConfig()
	if err != nil {
		return nil, err
	}

	mapper, err := cf.ToRESTMapper()
	if err != nil {
		return nil, err
	}
	c.client, err = client.New(config, client.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		return nil, err
	}

	c.discovery, err = discovery.NewDiscoveryClientForConfig(config)
	return c, err
}

func configFlags() *genericclioptions.ConfigFlags {
	cf := genericclioptions.NewConfigFlags(true)
	if kubeContext != "" {
		cf.Context = &kubeContext
	}
	return cf
}

// title returns the header breadcrumb starting with the context.
func (c *clients) title(parts ...string) []string {
	if c.context == "" {
		return parts
	}
	return append([]string{c.context}, parts...)
}

func numberPrinter() *message.Printer {
	return message.NewPrinter(numberLanguage(nbrFormatLanguage, os.Getenv))
}

// numberLanguage returns the language of the flag value or of the locale environment.
func numberLanguage(flag string, getenv func(string) string) language.Tag {
	candidates := []string{flag}
	for _, env := range []string{"LC_ALL", "LC_NUMERIC", "LANG"} {
		// de_CH.UTF-8@euro -> de-CH
		v, _, _ := strings.Cut(getenv(env), ".")
		v, _, _ = strings.Cut(v, "@")
		candidates = append(candidates, strings.ReplaceAll(v, "_", "-"))
	}
	for _, c := range candidates {
		if c == "" || c == "C" || c == "POSIX" {
			continue
		}
		if tag, err := language.Parse(c); err == nil {
			return tag
		}
	}
	return language.English
}

func verifyMetricsAvailable(dc *discovery.DiscoveryClient, resourceName string) error {
	apiGroups, err := dc.ServerGroups()
	if err != nil {
		return fmt.Errorf("failed to get server groups: %w", err)
	}

	for _, group := range apiGroups.Groups {
		if group.Name == metricsv1beta1.GroupName {
			// Check if the resource is available
			resources, err := dc.ServerResourcesForGroupVersion(metricsv1beta1.SchemeGroupVersion.String())
			if err != nil {
				return fmt.Errorf("failed to get %s resources: %w", metricsv1beta1.SchemeGroupVersion.String(), err)
			}

			for _, resource := range resources.APIResources {
				if resource.Name == resourceName {
					return nil
				}
			}
			return fmt.Errorf(
				"%s resource not found in %s on the current cluster",
				resourceName,
				metricsv1beta1.SchemeGroupVersion.String(),
			)
		}
	}

	return fmt.Errorf("%s API group not found on the current cluster", metricsv1beta1.GroupName)
}

// choose lets the user select one of the options. Without a terminal an error listing the options is returned.
func choose(reason string, options []string) (string, error) {
	slices.Sort(options)
	if !isTerminal() {
		return "", &resolveError{err: errors.New(reason), options: options}
	}
	return runPicker(reason, options)
}

// runMetrics starts the UI for the source.
func runMetrics(src source, initial sample) error {
	_, err := newProgram(newMetricsModel(src, interval, numberPrinter(), initial)).Run()
	return err
}

// finish maps the result of a command: an aborted selection is no error, other errors are shown full screen.
func finish(err error) error {
	if err == nil || errors.Is(err, errAborted) {
		return nil
	}
	return showError(err)
}

func completeNamespaces(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return completeNames(func(ctx context.Context, c *clients) ([]string, error) {
		list := &corev1.NamespaceList{}
		if err := c.client.List(ctx, list); err != nil {
			return nil, err
		}
		names := make([]string, 0, len(list.Items))
		for _, ns := range list.Items {
			names = append(names, ns.Name)
		}
		return names, nil
	})
}

func completeContexts(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	raw, err := configFlags().ToRawKubeConfigLoader().RawConfig()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	names := make([]string, 0, len(raw.Contexts))
	for name := range raw.Contexts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, cobra.ShellCompDirectiveNoFileComp
}

// completeNames runs a lookup against the cluster for shell completion.
func completeNames(lookup func(context.Context, *clients) ([]string, error)) ([]string, cobra.ShellCompDirective) {
	c, err := newClient()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	ctx, cancel := context.WithTimeout(context.Background(), completionTimeout)
	defer cancel()
	names, err := lookup(ctx, c)
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

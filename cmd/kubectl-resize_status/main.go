// kubectl-resize_status shows why in-place pod resizes have not been applied. Read-only.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/kubernetes"

	"github.com/spro1/kubectl-resize-status/pkg/capacity"
	"github.com/spro1/kubectl-resize-status/pkg/collect"
	"github.com/spro1/kubectl-resize-status/pkg/render"
	"github.com/spro1/kubectl-resize-status/pkg/rules"
	"github.com/spro1/kubectl-resize-status/pkg/state"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	flags := genericclioptions.NewConfigFlags(true)
	var (
		from string
		fail bool // exit 1: unfinished resizes with --exit-code, or a preflight that would not be accepted
	)
	// open returns the data source and the namespace to look in ("" = all).
	open := func() (collect.Source, string, error) {
		if from != "" {
			s, err := collect.Load(from)
			return s, *flags.Namespace, err // a snapshot has no current namespace: without -n, look everywhere
		}
		cfg, err := flags.ToRESTConfig()
		if err != nil {
			return nil, "", err
		}
		ns, _, err := flags.ToRawKubeConfigLoader().Namespace()
		if err != nil {
			return nil, "", err
		}
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return nil, "", err
		}
		// Resize conditions exist from v1.33; older clusters would silently show nothing.
		if v, err := cs.Discovery().ServerVersion(); err == nil && v.Major == "1" {
			if minor, err := strconv.Atoi(strings.TrimRight(v.Minor, "+")); err == nil && minor < 33 {
				fmt.Fprintf(os.Stderr, "warning: cluster is %s; in-place resize status needs v1.33 or newer, results will be empty\n", v.GitVersion)
			}
		}
		return collect.Cluster{Client: cs}, ns, nil
	}

	var (
		allNamespaces, all, exitCode bool
		node, reason, output         string
		olderThan                    time.Duration
	)
	root := &cobra.Command{
		Use:           "resize-status",
		Annotations:   map[string]string{cobra.CommandDisplayNameAnnotation: "kubectl resize-status"},
		Short:         "Show pods whose in-place resize has not been applied, and why",
		Version:       version,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			src, ns, err := open()
			if err != nil {
				return err
			}
			if allNamespaces {
				ns = ""
			}
			now := src.Now()
			var reps []state.Report
			err = src.EachPod(cmd.Context(), ns, node, func(pod *corev1.Pod) {
				r := state.Of(pod)
				fail = fail || (exitCode && r.Unfinished())
				switch {
				case !r.Unfinished() && !all:
				case reason != "" && !strings.EqualFold(reason, r.Reason):
				case olderThan > 0 && (r.Since == nil || now.Sub(r.Since.Time) < olderThan):
				default:
					reps = append(reps, r)
				}
			})
			if err != nil {
				return err
			}
			return render.List(cmd.OutOrStdout(), reps, output, now)
		},
	}
	flags.AddFlags(root.PersistentFlags())
	root.PersistentFlags().StringVar(&from, "from", "", "Read a snapshot file (`kubectl get pods,nodes -A -o yaml`) instead of the cluster")
	f := root.Flags()
	f.BoolVarP(&allNamespaces, "all-namespaces", "A", false, "List across all namespaces")
	f.StringVar(&node, "node", "", "Only pods on this node")
	f.StringVar(&reason, "reason", "", "Only this reason: deferred, infeasible or error")
	f.DurationVar(&olderThan, "older-than", 0, "Only resizes unfinished for at least this long, e.g. 10m")
	f.BoolVar(&all, "all", false, "Include pods with no unfinished resize")
	f.StringVarP(&output, "output", "o", "", "Output format: json, yaml or wide")
	f.BoolVar(&exitCode, "exit-code", false, "Exit with 1 if any pod in scope has an unfinished resize")

	root.AddCommand(&cobra.Command{
		Use:   "explain POD",
		Short: "Explain where and why one pod's resize is stuck",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, ns, err := open()
			if err != nil {
				return err
			}
			pod, err := src.Pod(cmd.Context(), ns, args[0])
			if err != nil {
				return err
			}
			r := state.Of(pod)
			var fits []capacity.Fit
			var capErr error
			if r.State == state.Pending && pod.Spec.NodeName != "" {
				var n *corev1.Node
				var pods []corev1.Pod
				if n, pods, capErr = nodeInfo(cmd.Context(), src, pod.Spec.NodeName); capErr == nil {
					fits = capacity.Check(pod, n, pods)
				}
			}
			render.Explain(cmd.OutOrStdout(), r, fits, capErr, src.Now())
			return nil
		},
	})

	var (
		container string
		podLevel  bool
		kubelet   bool
		files     []string
		values    = map[string]*string{"cpu request": new(string), "cpu limit": new(string), "memory request": new(string), "memory limit": new(string)}
	)
	preflight := &cobra.Command{
		Use:   "preflight (POD [-c CONTAINER] --cpu-request=... | -f MANIFEST)",
		Short: "Predict whether a resize would be applied, without requesting it",
		Long: "Predict whether a resize would be applied, without requesting it. Nothing is changed.\n\n" +
			"With -f, the resources in a Pod, Deployment, StatefulSet, DaemonSet or ReplicaSet manifest\n" +
			"are compared with the pods it selects that are running now.\n" +
			"Exits with 1 when any pod's resize would be rejected, infeasible or deferred.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			set := map[string]apiresource.Quantity{}
			for key, v := range values {
				if *v == "" {
					continue
				}
				q, err := apiresource.ParseQuantity(*v)
				if err != nil {
					return fmt.Errorf("--%s %q: %w", strings.ReplaceAll(key, " ", "-"), *v, err)
				}
				set[key] = q
			}
			if (len(args) == 1) == (len(files) > 0) {
				return errors.New("give either a POD with resource flags, or -f MANIFEST")
			}
			if len(args) == 1 && len(set) == 0 {
				return errors.New("give at least one of --cpu-request, --cpu-limit, --memory-request, --memory-limit")
			}
			if len(files) > 0 && (len(set) > 0 || container != "" || podLevel) {
				return errors.New("-f cannot be combined with -c, --pod-level or resource flags")
			}
			src, ns, err := open()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			nodes := map[string]nodeData{} // replicas often share a node
			run := func(cur, des *corev1.Pod, target string) {
				in := rules.Input{Current: cur, Desired: des, Target: target}
				if name := cur.Spec.NodeName; name != "" {
					d, ok := nodes[name]
					if !ok {
						d.node, d.pods, d.err = nodeInfo(ctx, src, name)
						if kubelet {
							var err error
							if d.kubelet, err = src.KubeletConfig(ctx, name); err != nil {
								fmt.Fprintf(os.Stderr, "warning: --check-kubelet: %v\n", err)
							}
						}
						nodes[name] = d
					}
					in.Node, in.NodePods, in.NodeErr, in.Kubelet = d.node, d.pods, d.err, d.kubelet
				}
				if rules.ShrinksMemoryLimit(cur, des) {
					// Optional: without the Metrics API (or access to it) the rule falls back to a warning.
					in.Usage, _ = src.MemoryUsage(ctx, cur.Namespace, cur.Name)
				}
				fs := rules.Check(in)
				render.Preflight(cmd.OutOrStdout(), fmt.Sprintf("Pod: %s/%s   Node: %s", cur.Namespace, cur.Name, cur.Spec.NodeName), fs)
				if _, ok := rules.Verdict(fs); !ok {
					fail = true
				}
			}

			if len(args) == 1 {
				pod, err := src.Pod(ctx, ns, args[0])
				if err != nil {
					return err
				}
				if !podLevel && container == "" {
					if len(pod.Spec.Containers) != 1 {
						return fmt.Errorf("pod %s has %d containers; choose one with -c, or use --pod-level", pod.Name, len(pod.Spec.Containers))
					}
					container = pod.Spec.Containers[0].Name
				}
				if podLevel {
					container = ""
				}
				des, err := rules.Apply(pod, container, set)
				if err != nil {
					return err
				}
				run(pod, des, container)
				return nil
			}

			infos, err := resource.NewLocalBuilder().Unstructured().
				FilenameParam(false, &resource.FilenameOptions{Filenames: files}).Flatten().Do().Infos()
			if err != nil {
				return err
			}
			for _, info := range infos {
				u := info.Object.(*unstructured.Unstructured)
				objNS := u.GetNamespace()
				if objNS == "" {
					objNS = ns
				}
				var spec corev1.PodSpec
				match := func(p *corev1.Pod) bool { return p.Name == u.GetName() }
				path := []string{"spec"}
				if u.GetKind() != "Pod" {
					path = []string{"spec", "template", "spec"}
					raw, ok, _ := unstructured.NestedMap(u.Object, "spec", "selector")
					var ls metav1.LabelSelector
					if !ok || runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &ls) != nil {
						return fmt.Errorf("%s/%s: -f supports Pod, Deployment, StatefulSet, DaemonSet and ReplicaSet", u.GetKind(), u.GetName())
					}
					sel, err := metav1.LabelSelectorAsSelector(&ls)
					if err != nil {
						return fmt.Errorf("%s/%s: %w", u.GetKind(), u.GetName(), err)
					}
					match = func(p *corev1.Pod) bool { return sel.Matches(labels.Set(p.Labels)) }
				}
				raw, ok, _ := unstructured.NestedMap(u.Object, path...)
				if !ok {
					return fmt.Errorf("%s/%s: no pod spec found", u.GetKind(), u.GetName())
				}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &spec); err != nil {
					return fmt.Errorf("%s/%s: %w", u.GetKind(), u.GetName(), err)
				}
				var pods []*corev1.Pod
				// shortcut: lists the namespace and filters here, upgrade to a server-side label selector if namespaces get huge
				err := src.EachPod(ctx, objNS, "", func(p *corev1.Pod) {
					if match(p) && p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
						pods = append(pods, p.DeepCopy())
					}
				})
				if err != nil {
					return err
				}
				if len(pods) == 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "%s/%s: no running pods to compare with\n", u.GetKind(), u.GetName())
				}
				for _, p := range pods {
					run(p, rules.FromTemplate(p, &spec), "")
				}
			}
			return nil
		},
	}
	pf := preflight.Flags()
	pf.StringVarP(&container, "container", "c", "", "Container to resize (default: the pod's only container)")
	pf.BoolVar(&podLevel, "pod-level", false, "Resize pod-level resources (spec.resources) instead of a container")
	pf.BoolVar(&kubelet, "check-kubelet", false, "Read the node's kubelet config to check CPU/Memory manager and swap settings (needs get on nodes/proxy)")
	pf.StringSliceVarP(&files, "filename", "f", nil, "Workload manifest to compare with its running pods")
	for key, v := range values {
		pf.StringVar(v, strings.ReplaceAll(key, " ", "-"), "", "Proposed "+key)
	}
	root.AddCommand(preflight)

	if err := root.ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
	if fail {
		os.Exit(1)
	}
}

type nodeData struct {
	kubelet *collect.KubeletConfig
	node    *corev1.Node
	pods    []corev1.Pod
	err     error
}

// nodeInfo needs get on nodes and cluster-wide list on pods; without them callers report the error and move on.
func nodeInfo(ctx context.Context, src collect.Source, name string) (*corev1.Node, []corev1.Pod, error) {
	node, err := src.Node(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	var pods []corev1.Pod
	err = src.EachPod(ctx, "", name, func(p *corev1.Pod) { pods = append(pods, *p) })
	if err != nil {
		return nil, nil, err
	}
	return node, pods, nil
}

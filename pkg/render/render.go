// Package render prints reports as table, wide, json or yaml.
package render

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/yaml"

	"github.com/spro1/kubectl-resize-status/pkg/capacity"
	"github.com/spro1/kubectl-resize-status/pkg/rules"
	"github.com/spro1/kubectl-resize-status/pkg/state"
)

func List(w io.Writer, reps []state.Report, format string, now time.Time) error {
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if reps == nil {
			reps = []state.Report{}
		}
		return enc.Encode(reps)
	case "yaml":
		b, err := yaml.Marshal(reps)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	case "", "wide":
	default:
		return fmt.Errorf("unknown output format %q (want json, yaml or wide)", format)
	}
	if len(reps) == 0 {
		fmt.Fprintln(w, "No unfinished resizes found.")
		return nil
	}
	wide := format == "wide"
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	header := "NAMESPACE\tPOD\tCONTAINER\tRESOURCE\tDESIRED\tAPPLIED\tSTATE\tREASON\tAGE"
	if wide {
		header += "\tALLOCATED\tNODE\tMESSAGE"
	}
	fmt.Fprintln(tw, header)
	counts := map[string]int{}
	for _, r := range reps {
		if r.Unfinished() {
			counts[r.State]++
		}
		rows := unfinished(r.Resources)
		if len(rows) == 0 {
			rows = r.Resources
		}
		if len(rows) == 0 {
			rows = []state.Resource{{Container: "-", Resource: "-", Desired: "-", Allocated: "-", Applied: "-"}}
		}
		for _, x := range rows {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s", r.Namespace, r.Pod, x.Container, x.Resource,
				x.Desired, x.Applied, r.State, dash(r.Reason), age(r, now))
			if wide {
				fmt.Fprintf(tw, "\t%s\t%s\t%s", x.Allocated, dash(r.Node), dash(r.Message))
			}
			fmt.Fprintln(tw)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	total := 0
	var parts []string
	for _, s := range []string{state.Pending, state.InProgress, state.Error, state.NotObserved} {
		if n := counts[s]; n > 0 {
			total += n
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	if total == 0 {
		fmt.Fprintln(w, "\nNo unfinished resizes found.")
	} else {
		fmt.Fprintf(w, "\n%d pod(s) with unfinished resizes (%s)\n", total, strings.Join(parts, ", "))
	}
	return nil
}

// Explain prints one pod. fits is nil when the capacity estimate was not attempted; capErr says why it failed.
func Explain(w io.Writer, r state.Report, fits []capacity.Fit, capErr error, now time.Time) {
	fmt.Fprintf(w, "Pod:      %s/%s   Node: %s   QoS: %s\n", r.Namespace, r.Pod, dash(r.Node), dash(r.QoS))
	st := r.State
	if r.Reason != "" && r.Reason != r.State {
		st += " (" + r.Reason + ")"
	}
	if a := age(r, now); a != "-" {
		st += " for " + a
	}
	fmt.Fprintf(w, "State:    %s\n", st)
	if r.Message != "" {
		fmt.Fprintf(w, "Message:  %s\n", r.Message)
	}

	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CONTAINER\tRESOURCE\tDESIRED\tALLOCATED\tAPPLIED\tPOLICY")
	for _, x := range r.Resources {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", x.Container, x.Resource, x.Desired, x.Allocated, x.Applied, x.Policy)
	}
	tw.Flush()

	var notes, next []string
	if r.State == state.Pending {
		fmt.Fprintln(w, "\nWhy (estimated by this plugin, not reported by the kubelet)")
		lacking, exceeding := false, false
		for _, f := range fits {
			switch {
			case f.ExceedsNode:
				exceeding = true
				fmt.Fprintf(w, "  ✗ pod wants %s %s but %s has only %s allocatable; it can never fit on this node\n",
					f.Wants.String(), f.Resource, r.Node, f.Allocatable.String())
				next = append(next, fmt.Sprintf("Lower the pod's total %s request to %s or less, or recreate it on a larger node",
					f.Resource, f.Allocatable.String()))
			case f.Lacks.Sign() > 0:
				lacking = true
				fmt.Fprintf(w, "  ✗ %s lacks %s %s for this resize\n", r.Node, f.Lacks.String(), f.Resource)
				fmt.Fprintf(w, "      allocatable %s, requested by other pods %s, this pod wants %s\n",
					f.Allocatable.String(), f.Others.String(), f.Wants.String())
				step := fmt.Sprintf("Free %s %s on %s", f.Lacks.String(), f.Resource, r.Node)
				// only worth saying when the node has room for more than the pod already holds
				if f.Free.Cmp(f.Holds) > 0 {
					step += fmt.Sprintf(", or lower the pod's total %s request to %s or less", f.Resource, f.Free.String())
				}
				next = append(next, step)
			default:
				fmt.Fprintf(w, "  ✓ %s fits (pod wants %s, %s available to it)\n", f.Resource, f.Wants.String(), f.Free.String())
			}
		}
		switch {
		case capErr != nil:
			fmt.Fprintf(w, "  ? node capacity not checked: %v\n", capErr)
		case fits == nil:
			fmt.Fprintln(w, "  ? node capacity not checked: pod is not assigned to a node")
		case r.Reason == corev1.PodReasonDeferred && !lacking && !exceeding:
			fmt.Fprintln(w, "  ! this estimate says the resize fits, but the kubelet reports Deferred; the kubelet's verdict wins")
		case r.Reason == corev1.PodReasonInfeasible && !exceeding:
			fmt.Fprintln(w, "  ! the request is within node allocatable, so the cause is not visible in the Pod API")
			fmt.Fprintln(w, "    (static CPU/Memory manager, swap and similar node settings are not checked); see Message")
		}
		for _, f := range fits {
			if f.Lacks.Sign() <= 0 || f.ExceedsNode || len(f.Holders) == 0 {
				continue
			}
			fmt.Fprintf(w, "\nLargest %s requests on %s (priority not higher than this pod)\n", f.Resource, r.Node)
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			for _, h := range f.Holders {
				fmt.Fprintf(tw, "  %s/%s\t%s %s\tpriority %d\n", h.Namespace, h.Pod, f.Resource, h.Request.String(), h.Priority)
			}
			tw.Flush()
		}
		if r.Reason == corev1.PodReasonDeferred {
			notes = append(notes, "kubelet retries Deferred resizes; order is priority, then Guaranteed before Burstable, then wait time")
		}
	}
	for _, x := range unfinished(r.Resources) {
		if x.Policy == string(corev1.RestartContainer) {
			notes = append(notes, fmt.Sprintf("%s/%s uses RestartContainer: the container restarts when this resize is applied", x.Container, x.Resource))
		}
		if r.State != state.Pending && x.Resource == "memory limit" {
			notes = append(notes, fmt.Sprintf("%s memory limit is changing: a decrease is not applied while usage is above the new limit", x.Container))
		}
	}
	if r.State == state.Done && len(unfinished(r.Resources)) > 0 {
		// seen on v1.36: a pod-level cpu request of 300m is reported back as 284m once applied
		notes = append(notes, "no resize is pending; applied values are read back from cgroups and can differ from the spec by rounding")
	}
	section(w, "Notes", notes)
	section(w, "Next steps", next)
}

// Preflight prints the plugin's prediction for one pod.
func Preflight(w io.Writer, title string, fs []rules.Finding) {
	fmt.Fprintln(w, title)
	for _, f := range fs {
		mark := "✗"
		switch f.Level {
		case rules.OK:
			mark = "✓"
		case rules.Unknown:
			mark = "?"
		case rules.Warn:
			mark = "!"
		}
		fmt.Fprintf(w, "  %s %s\n", mark, f.Text)
	}
	verdict, _ := rules.Verdict(fs)
	fmt.Fprintf(w, "Verdict: %s\n", verdict)
}

func section(w io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", title)
	for _, l := range lines {
		fmt.Fprintf(w, "  • %s\n", l)
	}
}

func unfinished(in []state.Resource) (out []state.Resource) {
	for _, x := range in {
		if x.Unfinished {
			out = append(out, x)
		}
	}
	return out
}

func age(r state.Report, now time.Time) string {
	if r.Since == nil {
		return "-"
	}
	return duration.HumanDuration(now.Sub(r.Since.Time))
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

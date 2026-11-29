// Package rules predicts what happens to a resize before it is requested (design §6.3).
// Everything here is this plugin's inference from the Pod and Node API, never the kubelet's verdict.
package rules

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	helpers "k8s.io/component-helpers/resource"
	"k8s.io/kubectl/pkg/util/qos"

	"github.com/spro1/kubectl-resize-status/pkg/capacity"
	"github.com/spro1/kubectl-resize-status/pkg/collect"
)

type Level int

// Ordered by severity: the verdict is the highest level found.
const (
	OK Level = iota
	Unknown
	Warn
	Deferred
	Refused // accepted by the API server, then not applied by the kubelet
	Infeasible
	Rejected
)

type Finding struct {
	Level Level
	Text  string
}

type Input struct {
	Current  *corev1.Pod
	Desired  *corev1.Pod  // Current with the proposed resources; see Apply and FromTemplate
	Target   string       // container named on the command line, if any
	Node     *corev1.Node // nil when unknown; NodeErr says why
	NodePods []corev1.Pod
	NodeErr  error
	Kubelet  *collect.KubeletConfig       // nil when not read
	Usage    map[string]resource.Quantity // memory in use per container; nil when not read
}

const podLevel = "pod-level"

var resizable = []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory}

// Apply returns a copy of pod with the given values set on one container, or on spec.resources
// when container is "". Keys of set are "cpu request", "cpu limit", "memory request", "memory limit".
func Apply(pod *corev1.Pod, container string, set map[string]resource.Quantity) (*corev1.Pod, error) {
	out := pod.DeepCopy()
	var target *corev1.ResourceRequirements
	if container == "" {
		if out.Spec.Resources == nil {
			return nil, fmt.Errorf("pod %s has no pod-level resources (spec.resources)", pod.Name)
		}
		target = out.Spec.Resources
	}
	for _, list := range [][]corev1.Container{out.Spec.InitContainers, out.Spec.Containers} {
		for i := range list {
			if list[i].Name == container {
				target = &list[i].Resources
			}
		}
	}
	if target == nil {
		for _, e := range pod.Spec.EphemeralContainers {
			if e.Name == container {
				return out, nil // Check rejects ephemeral targets
			}
		}
		return nil, fmt.Errorf("container %q not found in pod %s", container, pod.Name)
	}
	for key, q := range set {
		name, kind, _ := strings.Cut(key, " ")
		list := &target.Requests
		if kind == "limit" {
			list = &target.Limits
		}
		if *list == nil {
			*list = corev1.ResourceList{}
		}
		(*list)[corev1.ResourceName(name)] = q
	}
	return out, nil
}

// FromTemplate returns a copy of pod carrying the resources of a workload's pod template.
// Containers are matched by name; containers only one side has (injected sidecars) are left alone.
func FromTemplate(pod *corev1.Pod, tmpl *corev1.PodSpec) *corev1.Pod {
	out := pod.DeepCopy()
	want := map[string]corev1.ResourceRequirements{}
	for _, list := range [][]corev1.Container{tmpl.InitContainers, tmpl.Containers} {
		for _, c := range list {
			want[c.Name] = c.Resources
		}
	}
	for _, list := range [][]corev1.Container{out.Spec.InitContainers, out.Spec.Containers} {
		for i := range list {
			if r, ok := want[list[i].Name]; ok {
				list[i].Resources = *r.DeepCopy()
			}
		}
	}
	out.Spec.Resources = tmpl.Resources.DeepCopy()
	return out
}

type change struct {
	owner     string // container name or podLevel
	name      corev1.ResourceName
	kind      string // request | limit
	old, new  *resource.Quantity
	policy    corev1.ResourceResizeRestartPolicy
	plainInit bool // non-sidecar init container
}

func (c change) String() string { return fmt.Sprintf("%s: %s %s", c.owner, c.name, c.kind) }

func changes(cur, des *corev1.Pod) []change {
	var out []change
	diff := func(owner string, a, b corev1.ResourceRequirements, policies []corev1.ContainerResizePolicy, plainInit bool) {
		for _, kind := range []string{"request", "limit"} {
			x, y := a.Requests, b.Requests
			if kind == "limit" {
				x, y = a.Limits, b.Limits
			}
			names := map[corev1.ResourceName]bool{}
			for n := range x {
				names[n] = true
			}
			for n := range y {
				names[n] = true
			}
			for _, n := range sortedNames(names) {
				c := change{owner: owner, name: n, kind: kind, policy: corev1.NotRequired, plainInit: plainInit}
				if q, ok := x[n]; ok {
					c.old = &q
				}
				if q, ok := y[n]; ok {
					c.new = &q
				}
				if c.old != nil && c.new != nil && c.old.Cmp(*c.new) == 0 {
					continue
				}
				for _, p := range policies {
					if p.ResourceName == n {
						c.policy = p.RestartPolicy
					}
				}
				out = append(out, c)
			}
		}
	}
	desired := map[string]corev1.Container{}
	for _, list := range [][]corev1.Container{des.Spec.InitContainers, des.Spec.Containers} {
		for _, c := range list {
			desired[c.Name] = c
		}
	}
	for _, c := range cur.Spec.InitContainers {
		sidecar := c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		diff(c.Name, c.Resources, desired[c.Name].Resources, c.ResizePolicy, !sidecar)
	}
	for _, c := range cur.Spec.Containers {
		diff(c.Name, c.Resources, desired[c.Name].Resources, c.ResizePolicy, false)
	}
	var a, b corev1.ResourceRequirements
	if cur.Spec.Resources != nil {
		a = *cur.Spec.Resources
	}
	if des.Spec.Resources != nil {
		b = *des.Spec.Resources
	}
	diff(podLevel, a, b, nil, false)
	return out
}

func sortedNames(set map[corev1.ResourceName]bool) []corev1.ResourceName {
	// cpu and memory first, in a fixed order, so output is stable
	var out []corev1.ResourceName
	for _, n := range resizable {
		if set[n] {
			out = append(out, n)
			delete(set, n)
		}
	}
	var rest []string
	for n := range set {
		rest = append(rest, string(n))
	}
	sort.Strings(rest)
	for _, n := range rest {
		out = append(out, corev1.ResourceName(n))
	}
	return out
}

// Check runs every rule of design §6.3.
func Check(in Input) []Finding {
	var fs []Finding
	add := func(l Level, format string, args ...any) { fs = append(fs, Finding{l, fmt.Sprintf(format, args...)}) }
	cur, des := in.Current, in.Desired
	nodeName := cur.Spec.NodeName

	// Ephemeral containers and plain init containers are never resizable.
	for _, e := range cur.Spec.EphemeralContainers {
		if in.Target != "" && e.Name == in.Target {
			add(Rejected, "%s is an ephemeral container; ephemeral containers cannot be resized", e.Name)
			return fs
		}
	}
	// Windows pods do not support in-place resize.
	if (cur.Spec.OS != nil && cur.Spec.OS.Name == corev1.Windows) || cur.Spec.NodeSelector[corev1.LabelOSStable] == "windows" ||
		(in.Node != nil && in.Node.Labels[corev1.LabelOSStable] == "windows") {
		add(Rejected, "Windows pods do not support in-place resize")
	}

	if nodeName == "" {
		add(Unknown, "pod is not assigned to a node yet; node checks are skipped")
	}

	chs := changes(cur, des)
	pending := helpers.IsPodResizeDeferred(cur) || helpers.IsPodResizeInfeasible(cur)
	if len(chs) == 0 && !pending {
		if len(fs) == 0 {
			add(OK, "nothing to resize: the proposed values equal the current spec")
		}
		return fs
	}

	// Only cpu and memory can be resized.
	other := false
	for _, c := range chs {
		if c.name != corev1.ResourceCPU && c.name != corev1.ResourceMemory {
			other = true
			add(Rejected, "%s changes; only cpu and memory can be resized in place", c)
		}
	}
	if !other {
		add(OK, "only cpu and memory change")
	}

	// QoS class is fixed at creation.
	before, after := cur.Status.QOSClass, qos.ComputePodQOS(des)
	if before == "" {
		before = qos.ComputePodQOS(cur)
	}
	if before != after {
		add(Rejected, "QoS class would change from %s to %s; it is fixed at pod creation", before, after)
	} else {
		add(OK, "QoS class stays %s", before)
	}

	for _, c := range chs {
		resizableName := c.name == corev1.ResourceCPU || c.name == corev1.ResourceMemory
		// Requests and limits cannot be removed once set.
		if c.new == nil {
			add(Rejected, "%s would be removed; a value cannot be removed once set", c)
			continue
		}
		if c.plainInit {
			add(Rejected, "%s: %s is a non-restartable init container; only sidecars and regular containers can be resized", c, c.owner)
			continue
		}
		if !resizableName {
			continue
		}
		if c.policy == corev1.RestartContainer {
			// restartPolicy Never cannot be combined with RestartContainer.
			if cur.Spec.RestartPolicy == corev1.RestartPolicyNever {
				add(Rejected, "%s: resizePolicy is RestartContainer but the pod's restartPolicy is Never", c)
			} else {
				add(Warn, "%s: resizePolicy is RestartContainer (container will restart)", c)
			}
		}
		// Shrinking a memory limit without a restart is refused while usage is above the new limit.
		if from := shrinksFrom(cur, c); from != nil && c.policy != corev1.RestartContainer {
			switch used, ok := in.Usage[c.owner]; {
			case !ok:
				add(Warn, "%s shrinks %s -> %s: the kubelet refuses this while usage is above the new limit (usage not checked)", c, from, c.new)
			case used.Cmp(*c.new) > 0:
				add(Refused, "%s shrinks %s -> %s but the container uses %s: the kubelet refuses a limit below current usage", c, from, c.new, used.String())
			default:
				add(OK, "%s shrinks %s -> %s; current usage %s is below it", c, from, c.new, used.String())
			}
		}
	}
	// A request above its limit is invalid.
	if msg := overLimit(des); msg != "" {
		add(Rejected, "%s", msg)
	}

	// Static CPU / Memory manager: invisible in the Pod API, so say what we could not check.
	// Verified on v1.35: with a static policy the kubelet answers Infeasible for every Guaranteed pod,
	// whichever resource changes and whether or not the pod holds exclusive CPUs.
	if after == corev1.PodQOSGuaranteed {
		switch {
		case in.Kubelet == nil:
			add(Unknown, "pod is Guaranteed: if %s uses the static CPU or Memory manager policy this resize is Infeasible (kubelet config not checked; see --check-kubelet)", orNode(nodeName))
		case in.Kubelet.CPUManagerPolicy == "static":
			add(Infeasible, "%s uses the static CPU manager, which makes any resize of a Guaranteed pod Infeasible", nodeName)
		case strings.EqualFold(in.Kubelet.MemoryManagerPolicy, "Static"):
			add(Infeasible, "%s uses the Static Memory manager, which makes any resize of a Guaranteed pod Infeasible", nodeName)
		}
	}
	// A node that merely has swap space says nothing: the kubelet default is NoSwap.
	if in.Node != nil && in.Node.Status.NodeInfo.Swap != nil && in.Node.Status.NodeInfo.Swap.Capacity != nil &&
		*in.Node.Status.NodeInfo.Swap.Capacity > 0 && after == corev1.PodQOSBurstable {
		for _, c := range chs {
			if c.name != corev1.ResourceMemory || c.new == nil || c.policy == corev1.RestartContainer {
				continue
			}
			switch {
			case in.Kubelet == nil:
				add(Unknown, "%s: %s has swap space; if its kubelet uses LimitedSwap, memory is only resizable with resizePolicy RestartContainer (kubelet config not checked; see --check-kubelet)", c, nodeName)
			case in.Kubelet.MemorySwap.SwapBehavior == "LimitedSwap":
				add(Warn, "%s: %s uses LimitedSwap; if this pod has swap, memory is only resizable with resizePolicy RestartContainer", c, nodeName)
			}
		}
	}

	// Node capacity: beyond allocatable is Infeasible, taken by other pods is Deferred.
	was := helpers.PodRequests(cur, helpers.PodResourcesOptions{})
	now := helpers.PodRequests(des, helpers.PodResourcesOptions{})
	grows := map[corev1.ResourceName]bool{}
	for _, n := range resizable {
		w, d := was[n], now[n]
		grows[n] = d.Cmp(w) > 0 || (pending && !d.IsZero())
	}
	switch {
	case !grows[corev1.ResourceCPU] && !grows[corev1.ResourceMemory]:
		add(OK, "requests do not grow; no extra node capacity is needed")
	case in.Node == nil && in.NodeErr != nil:
		add(Unknown, "node capacity not checked: %v", in.NodeErr)
	case in.Node == nil: // unscheduled; already reported above
	default:
		for _, f := range capacity.Check(des, in.Node, in.NodePods) {
			switch {
			case !grows[f.Resource]:
			case f.ExceedsNode:
				add(Infeasible, "%s: pod wants %s but %s has only %s allocatable (would be Infeasible; API servers from v1.36 reject it outright)",
					f.Resource, f.Wants.String(), nodeName, f.Allocatable.String())
			case f.Lacks.Sign() > 0:
				text := fmt.Sprintf("%s: %s lacks %s (would be Deferred)", f.Resource, nodeName, f.Lacks.String())
				if len(f.Holders) > 0 {
					var hs []string
					for i, h := range f.Holders {
						if i == 3 { // explain shows the full list
							break
						}
						hs = append(hs, fmt.Sprintf("%s/%s %s", h.Namespace, h.Pod, h.Request.String()))
					}
					text += "; largest requests: " + strings.Join(hs, ", ")
				}
				add(Deferred, "%s", text)
			default:
				add(OK, "%s fits on %s (pod wants %s, %s available to it)", f.Resource, nodeName, f.Wants.String(), f.Free.String())
			}
		}
	}
	return fs
}

func overLimit(pod *corev1.Pod) string {
	check := func(owner string, r corev1.ResourceRequirements) string {
		for _, n := range resizable {
			req, hasReq := r.Requests[n]
			lim, hasLim := r.Limits[n]
			if hasReq && hasLim && req.Cmp(lim) > 0 {
				return fmt.Sprintf("%s: %s request %s exceeds its limit %s", owner, n, req.String(), lim.String())
			}
		}
		return ""
	}
	for _, list := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for _, c := range list {
			if msg := check(c.Name, c.Resources); msg != "" {
				return msg
			}
		}
	}
	if pod.Spec.Resources != nil {
		return check(podLevel, *pod.Spec.Resources)
	}
	return ""
}

// ShrinksMemoryLimit reports whether the proposal lowers any memory limit, which is when usage matters.
func ShrinksMemoryLimit(cur, des *corev1.Pod) bool {
	for _, c := range changes(cur, des) {
		if shrinksFrom(cur, c) != nil {
			return true
		}
	}
	return false
}

// shrinksFrom returns the memory limit a change shrinks from, or nil if it is not a memory limit
// shrink. The baseline is the limit the container runs with now: when an earlier shrink is still
// unapplied the spec already holds a lower value, and comparing with that would hide the shrink.
func shrinksFrom(cur *corev1.Pod, c change) *resource.Quantity {
	if c.name != corev1.ResourceMemory || c.kind != "limit" || c.new == nil {
		return nil
	}
	from := c.old
	for _, list := range [][]corev1.ContainerStatus{cur.Status.InitContainerStatuses, cur.Status.ContainerStatuses} {
		for _, st := range list {
			if st.Name != c.owner || st.Resources == nil {
				continue
			}
			if applied, ok := st.Resources.Limits[corev1.ResourceMemory]; ok && (from == nil || applied.Cmp(*from) > 0) {
				from = &applied
			}
		}
	}
	if from == nil || c.new.Cmp(*from) >= 0 {
		return nil
	}
	return from
}

func orNode(name string) string {
	if name == "" {
		return "the node"
	}
	return name
}

// Verdict summarizes findings; ok is false when the resize would not be applied as requested.
func Verdict(fs []Finding) (text string, ok bool) {
	top := OK
	for _, f := range fs {
		if f.Level > top {
			top = f.Level
		}
	}
	switch top {
	case Rejected:
		return "would be REJECTED", false
	case Infeasible:
		return "would be INFEASIBLE", false
	case Refused:
		return "would be REFUSED by the kubelet", false
	case Deferred:
		return "would be DEFERRED", false
	case Warn:
		return "would be ACCEPTED, with the warnings above", true
	case Unknown:
		return "would be ACCEPTED, as far as could be checked", true
	}
	return "would be ACCEPTED", true
}

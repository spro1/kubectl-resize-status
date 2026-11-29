// Package state classifies a pod's in-place resize state from the Pod API only (design §6.2).
package state

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	Pending     = "Pending"
	InProgress  = "InProgress"
	Error       = "Error"
	NotObserved = "NotObserved"
	Done        = "Done"
)

// Resource is one resizable value of one container.
type Resource struct {
	Container  string `json:"container"`
	Resource   string `json:"resource"` // "cpu request", "memory limit", ...
	Desired    string `json:"desired"`
	Allocated  string `json:"allocated"`
	Applied    string `json:"applied"`
	Policy     string `json:"policy"`
	Unfinished bool   `json:"unfinished"`
}

type Report struct {
	Namespace string       `json:"namespace"`
	Pod       string       `json:"pod"`
	Node      string       `json:"node"`
	QoS       string       `json:"qos"`
	State     string       `json:"state"`
	Reason    string       `json:"reason,omitempty"`
	Message   string       `json:"message,omitempty"` // kubelet's words, passed through untouched
	Since     *metav1.Time `json:"since,omitempty"`
	Resources []Resource   `json:"resources"`
}

func (r Report) Unfinished() bool { return r.State != Done }

// Of judges by condition type and reason only; kubelet messages are never parsed.
func Of(pod *corev1.Pod) Report {
	r := Report{
		Namespace: pod.Namespace,
		Pod:       pod.Name,
		Node:      pod.Spec.NodeName,
		QoS:       string(pod.Status.QOSClass),
		State:     Done,
		Resources: resources(pod),
	}
	pending, progress := cond(pod, corev1.PodResizePending), cond(pod, corev1.PodResizeInProgress)
	switch {
	case progress != nil && progress.Reason == corev1.PodReasonError:
		r.set(Error, progress)
	case pending != nil:
		r.set(Pending, pending)
	case progress != nil:
		r.set(InProgress, progress)
	// observedGeneration 0 means the kubelet does not report it (unscheduled pod, or pre-1.34 default).
	case pod.Status.ObservedGeneration != 0 && pod.Generation > pod.Status.ObservedGeneration:
		r.State = NotObserved
		r.Message = fmt.Sprintf("kubelet has not observed the latest spec (generation %d, observed %d)",
			pod.Generation, pod.Status.ObservedGeneration)
	}
	return r
}

func (r *Report) set(state string, c *corev1.PodCondition) {
	r.State, r.Reason, r.Message = state, c.Reason, c.Message
	if !c.LastTransitionTime.IsZero() {
		r.Since = &c.LastTransitionTime
	}
}

func cond(pod *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i := range pod.Status.Conditions {
		if c := &pod.Status.Conditions[i]; c.Type == t && c.Status == corev1.ConditionTrue {
			return c
		}
	}
	return nil
}

// PodLevel is the CONTAINER value of rows that describe pod-level resources (spec.resources).
const PodLevel = "(pod)"

func resources(pod *corev1.Pod) []Resource {
	statuses := map[string]*corev1.ContainerStatus{}
	for _, list := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range list {
			statuses[list[i].Name] = &list[i]
		}
	}
	var containers []corev1.Container
	for _, c := range pod.Spec.InitContainers {
		// only sidecars (restartable init containers) can be resized
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, c)
		}
	}
	containers = append(containers, pod.Spec.Containers...)

	var out []Resource
	for _, c := range containers {
		var allocated corev1.ResourceList
		var applied *corev1.ResourceRequirements
		if st := statuses[c.Name]; st != nil {
			allocated = st.AllocatedResources
			if st.State.Running != nil {
				applied = st.Resources
			}
		}
		out = append(out, rows(c.Name, c.Resources, allocated, applied, c.ResizePolicy)...)
	}
	if pod.Spec.Resources != nil {
		out = append(out, rows(PodLevel, *pod.Spec.Resources, pod.Status.AllocatedResources, pod.Status.Resources, nil)...)
	}
	return out
}

func rows(owner string, spec corev1.ResourceRequirements, allocated corev1.ResourceList,
	applied *corev1.ResourceRequirements, policies []corev1.ContainerResizePolicy) []Resource {
	var out []Resource
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		policy := string(corev1.NotRequired)
		for _, p := range policies {
			if p.ResourceName == name {
				policy = string(p.RestartPolicy)
			}
		}
		for _, kind := range []string{"request", "limit"} {
			want, got := spec.Requests, corev1.ResourceList(nil)
			if applied != nil {
				got = applied.Requests
			}
			if kind == "limit" {
				want = spec.Limits
				if applied != nil {
					got = applied.Limits
				}
			}
			desired, ok := want[name]
			if !ok {
				continue
			}
			row := Resource{Container: owner, Resource: string(name) + " " + kind,
				Desired: desired.String(), Allocated: "-", Applied: "-", Policy: policy}
			if a, ok := allocated[name]; ok && kind == "request" {
				row.Allocated = a.String()
				row.Unfinished = a.Cmp(desired) != 0
			}
			if a, ok := got[name]; ok {
				row.Applied = a.String()
				row.Unfinished = row.Unfinished || a.Cmp(desired) != 0
			}
			out = append(out, row)
		}
	}
	return out
}

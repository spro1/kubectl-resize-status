// Package capacity estimates whether a pod's desired requests fit on its node (design §6.4).
package capacity

import (
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	helpers "k8s.io/component-helpers/resource"
)

type Holder struct {
	Namespace, Pod string
	Request        resource.Quantity
	Priority       int32
}

// Fit is the plugin's own estimate for one resource. It is an inference, not the kubelet's verdict.
type Fit struct {
	Resource    corev1.ResourceName
	Allocatable resource.Quantity
	Others      resource.Quantity // requested by the other pods on the node
	Wants       resource.Quantity // this pod's desired total request
	Holds       resource.Quantity // what the kubelet has allocated to this pod now
	Free        resource.Quantity // Allocatable - Others; may be negative
	Lacks       resource.Quantity // Wants - Free; > 0 means it does not fit
	ExceedsNode bool              // Wants > Allocatable: can never fit on this node
	Holders     []Holder          // largest holders with priority <= this pod's
}

const maxHolders = 5

// Check counts other pods the way the kubelet does when it admits a resize: by what it has allocated to them.
func Check(pod *corev1.Pod, node *corev1.Node, podsOnNode []corev1.Pod) []Fit {
	wants := helpers.PodRequests(pod, helpers.PodResourcesOptions{})
	held := make([]corev1.ResourceList, len(podsOnNode))
	for i := range podsOnNode {
		held[i] = allocated(&podsOnNode[i])
	}
	var fits []Fit
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		f := Fit{Resource: name, Allocatable: node.Status.Allocatable[name], Wants: wants[name], Holds: allocated(pod)[name]}
		f.Others = *resource.NewQuantity(0, f.Allocatable.Format)
		for i := range podsOnNode {
			p := &podsOnNode[i]
			if p.UID == pod.UID || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
				continue
			}
			req := held[i][name]
			f.Others.Add(req)
			if !req.IsZero() && priority(p) <= priority(pod) {
				f.Holders = append(f.Holders, Holder{p.Namespace, p.Name, req, priority(p)})
			}
		}
		sort.SliceStable(f.Holders, func(i, j int) bool { return f.Holders[i].Request.Cmp(f.Holders[j].Request) > 0 })
		if len(f.Holders) > maxHolders {
			f.Holders = f.Holders[:maxHolders]
		}
		f.Free = f.Allocatable.DeepCopy()
		f.Free.Sub(f.Others)
		f.Lacks = f.Wants.DeepCopy()
		f.Lacks.Sub(f.Free)
		f.ExceedsNode = f.Wants.Cmp(f.Allocatable) > 0
		fits = append(fits, f)
	}
	return fits
}

// allocated is what the kubelet has admitted for p. A pod whose own resize is still Deferred holds
// its old size, not the size it asked for.
func allocated(p *corev1.Pod) corev1.ResourceList {
	c := p.DeepCopy()
	found := false
	use := func(containers []corev1.Container, statuses []corev1.ContainerStatus) {
		for i := range containers {
			for _, st := range statuses {
				if st.Name == containers[i].Name && st.AllocatedResources != nil {
					containers[i].Resources.Requests = st.AllocatedResources
					found = true
				}
			}
		}
	}
	use(c.Spec.InitContainers, p.Status.InitContainerStatuses)
	use(c.Spec.Containers, p.Status.ContainerStatuses)
	if !found {
		// No allocation reported (not started, or a kubelet that does not publish it): assume the largest
		// of desired and applied, which errs towards predicting Deferred.
		return helpers.PodRequests(p, helpers.PodResourcesOptions{UseStatusResources: true, InPlacePodLevelResourcesVerticalScalingEnabled: true})
	}
	if c.Spec.Resources != nil && p.Status.AllocatedResources != nil {
		c.Spec.Resources.Requests = p.Status.AllocatedResources
	}
	return helpers.PodRequests(c, helpers.PodResourcesOptions{})
}

func priority(p *corev1.Pod) int32 {
	if p.Spec.Priority == nil {
		return 0
	}
	return *p.Spec.Priority
}

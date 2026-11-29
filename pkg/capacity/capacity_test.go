package capacity

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func pod(name, cpu string, prio int32, phase corev1.PodPhase) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(name)},
		Spec: corev1.PodSpec{Priority: &prio, Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)},
		}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestCheck(t *testing.T) {
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("16"), corev1.ResourceMemory: resource.MustParse("32Gi"),
	}}}
	target := pod("target", "2", 10, corev1.PodRunning)
	others := []corev1.Pod{
		target, // must not count itself
		pod("big", "12", 0, corev1.PodRunning),
		pod("small", "600m", 0, corev1.PodRunning),
		pod("vip", "2", 100, corev1.PodRunning),      // counted, but not listed: higher priority
		pod("finished", "8", 0, corev1.PodSucceeded), // terminal pods hold nothing
	}
	// big asked for 14 but its resize is Deferred: the kubelet still counts the 12 it allocated.
	others[1].Spec.Containers[0].Name = "c"
	others[1].Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("14")
	others[1].Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "c", AllocatedResources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("12")},
	}}
	// Without a reported allocation, a pod counts as the max of spec and status.
	others[2].Status.ContainerStatuses = []corev1.ContainerStatus{{
		Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("400m")}},
	}}

	cpu := Check(&target, node, others)[0]
	if got := cpu.Others.String(); got != "14600m" {
		t.Errorf("others = %s, want 14600m", got)
	}
	if got := cpu.Holds.String(); got != "2" {
		t.Errorf("holds = %s, want 2", got)
	}
	if got := cpu.Lacks.String(); got != "600m" {
		t.Errorf("lacks = %s, want 600m", got)
	}
	if cpu.ExceedsNode {
		t.Error("2 cpu on a 16 cpu node must not exceed the node")
	}
	if len(cpu.Holders) != 2 || cpu.Holders[0].Pod != "big" || cpu.Holders[1].Pod != "small" {
		t.Errorf("holders = %+v, want big then small", cpu.Holders)
	}

	huge := pod("huge", "32", 0, corev1.PodRunning)
	if !Check(&huge, node, others)[0].ExceedsNode {
		t.Error("32 cpu on a 16 cpu node must exceed the node")
	}
	if mem := Check(&target, node, others)[1]; mem.Lacks.Sign() > 0 {
		t.Errorf("memory must fit, lacks %s", mem.Lacks.String())
	}
}

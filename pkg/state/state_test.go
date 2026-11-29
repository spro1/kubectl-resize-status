package state

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func rl(cpu string) corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}
}

// pod wants 2 cpu; applied is what the running container reports.
func pod(applied string, gen, observed int64, conds ...corev1.PodCondition) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Generation: gen},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:         "app",
			Resources:    corev1.ResourceRequirements{Requests: rl("2")},
			ResizePolicy: []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceCPU, RestartPolicy: corev1.RestartContainer}},
		}}},
		Status: corev1.PodStatus{
			ObservedGeneration: observed,
			Conditions:         conds,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:               "app",
				State:              corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				AllocatedResources: rl(applied),
				Resources:          &corev1.ResourceRequirements{Requests: rl(applied)},
			}},
		},
	}
}

func c(t corev1.PodConditionType, reason string) corev1.PodCondition {
	return corev1.PodCondition{Type: t, Status: corev1.ConditionTrue, Reason: reason, Message: "from kubelet"}
}

// One case per row of design §6.2.
func TestOf(t *testing.T) {
	tests := []struct {
		name          string
		pod           *corev1.Pod
		state, reason string
		unfinishedRow bool
	}{
		{"deferred", pod("1", 2, 2, c(corev1.PodResizePending, "Deferred")), Pending, "Deferred", true},
		{"infeasible", pod("1", 2, 2, c(corev1.PodResizePending, "Infeasible")), Pending, "Infeasible", true},
		{"in progress", pod("1", 2, 2, c(corev1.PodResizeInProgress, "")), InProgress, "", true},
		{"error", pod("1", 2, 2, c(corev1.PodResizeInProgress, "Error")), Error, "Error", true},
		{"error wins over pending", pod("1", 2, 2, c(corev1.PodResizePending, "Deferred"), c(corev1.PodResizeInProgress, "Error")), Error, "Error", true},
		{"not observed", pod("1", 3, 2), NotObserved, "", true},
		{"observedGeneration unset is not NotObserved", pod("2", 3, 0), Done, "", false},
		{"done", pod("2", 2, 2), Done, "", false},
		{"condition False is ignored", pod("2", 2, 2, corev1.PodCondition{Type: corev1.PodResizePending, Status: corev1.ConditionFalse}), Done, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Of(tt.pod)
			if r.State != tt.state || r.Reason != tt.reason {
				t.Fatalf("got %s/%q, want %s/%q", r.State, r.Reason, tt.state, tt.reason)
			}
			if len(r.Resources) != 1 {
				t.Fatalf("want 1 resource row, got %+v", r.Resources)
			}
			row := r.Resources[0]
			if row.Unfinished != tt.unfinishedRow || row.Resource != "cpu request" || row.Desired != "2" || row.Policy != "RestartContainer" {
				t.Fatalf("unexpected row %+v", row)
			}
		})
	}
}

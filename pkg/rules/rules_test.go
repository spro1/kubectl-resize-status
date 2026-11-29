package rules

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/spro1/kubectl-resize-status/pkg/collect"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func q(s string) resource.Quantity { return resource.MustParse(s) }

// Burstable pod on n1: cpu 1, memory 1Gi (limit 2Gi). n1 has 8 cpu, of which ns/big holds 6.
func base() Input {
	cur := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "target", UID: "target"},
		Spec: corev1.PodSpec{NodeName: "n1", RestartPolicy: corev1.RestartPolicyAlways, Containers: []corev1.Container{{
			Name: "app",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: q("1"), corev1.ResourceMemory: q("1Gi")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: q("2Gi")},
			},
		}}},
	}
	big := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "big", UID: "big"},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: q("6")}},
		}}},
	}
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: q("8"), corev1.ResourceMemory: q("16Gi"),
	}}}
	return Input{Current: cur, Node: node, NodePods: []corev1.Pod{*cur, big}}
}

func guaranteed(p *corev1.Pod, cpu string) {
	r := &p.Spec.Containers[0].Resources
	r.Requests = corev1.ResourceList{corev1.ResourceCPU: q(cpu), corev1.ResourceMemory: q("1Gi")}
	r.Limits = r.Requests.DeepCopy()
}

// One case per row of design §6.3, plus the accepted path.
func TestCheck(t *testing.T) {
	tests := []struct {
		name    string
		current func(*Input)      // adjusts the starting state
		desire  func(*corev1.Pod) // the proposed resize
		want    Level
		text    string
	}{
		{"accepted", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			OK, "cpu fits on n1"},
		{"resource other than cpu and memory", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests["example.com/gpu"] = q("1") },
			Rejected, "only cpu and memory can be resized"},
		{"QoS class changes", nil,
			func(p *corev1.Pod) { guaranteed(p, "1") },
			Rejected, "QoS class would change from Burstable to Guaranteed"},
		{"limit removed", nil,
			func(p *corev1.Pod) { delete(p.Spec.Containers[0].Resources.Limits, corev1.ResourceMemory) },
			Rejected, "cannot be removed once set"},
		{"ephemeral container",
			func(in *Input) {
				in.Target = "dbg"
				in.Current.Spec.EphemeralContainers = []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "dbg"}}}
			},
			func(*corev1.Pod) {},
			Rejected, "ephemeral containers cannot be resized"},
		{"non-restartable init container",
			func(in *Input) {
				in.Current.Spec.InitContainers = []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q("100m")}}}}
			},
			func(p *corev1.Pod) { p.Spec.InitContainers[0].Resources.Requests[corev1.ResourceCPU] = q("200m") },
			Rejected, "non-restartable init container"},
		{"windows pod",
			func(in *Input) { in.Current.Spec.OS = &corev1.PodOS{Name: corev1.Windows} },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			Rejected, "Windows pods do not support"},
		{"static CPU/Memory manager cannot be ruled out",
			func(in *Input) { guaranteed(in.Current, "1") },
			func(p *corev1.Pod) { guaranteed(p, "2") },
			Unknown, "static CPU or Memory manager"},
		{"swap node, memory without restart",
			func(in *Input) { in.Node.Status.NodeInfo.Swap = &corev1.NodeSwapStatus{Capacity: new(int64(1 << 30))} },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = q("1536Mi") },
			Unknown, "n1 has swap space"},
		{"swap node with LimitedSwap, memory without restart",
			func(in *Input) {
				in.Node.Status.NodeInfo.Swap = &corev1.NodeSwapStatus{Capacity: new(int64(1 << 30))}
				in.Kubelet = &collect.KubeletConfig{}
				in.Kubelet.MemorySwap.SwapBehavior = "LimitedSwap"
			},
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = q("1536Mi") },
			Warn, "n1 uses LimitedSwap"},
		{"swap node with NoSwap is not worth a word",
			func(in *Input) {
				in.Node.Status.NodeInfo.Swap = &corev1.NodeSwapStatus{Capacity: new(int64(1 << 30))}
				in.Kubelet = &collect.KubeletConfig{}
			},
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = q("1536Mi") },
			OK, "memory fits on n1"},
		{"static CPU manager, whole CPUs",
			func(in *Input) {
				guaranteed(in.Current, "1")
				in.Kubelet = &collect.KubeletConfig{CPUManagerPolicy: "static"}
			},
			func(p *corev1.Pod) { guaranteed(p, "2") },
			Infeasible, "static CPU manager"},
		{"static CPU manager, fractional CPUs are refused just the same",
			func(in *Input) {
				guaranteed(in.Current, "500m")
				in.Kubelet = &collect.KubeletConfig{CPUManagerPolicy: "static"}
			},
			func(p *corev1.Pod) { guaranteed(p, "700m") },
			Infeasible, "static CPU manager"},
		{"Static Memory manager",
			func(in *Input) {
				guaranteed(in.Current, "500m")
				in.Kubelet = &collect.KubeletConfig{MemoryManagerPolicy: "Static"}
			},
			func(p *corev1.Pod) {
				guaranteed(p, "500m")
				p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = q("2Gi")
				p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("2Gi")
			},
			Infeasible, "Static Memory manager"},
		{"memory limit shrink below usage",
			func(in *Input) { in.Usage = map[string]resource.Quantity{"app": q("1800Mi")} },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("1536Mi") },
			Refused, "the container uses 1800Mi"},
		{"memory limit raised in the spec but still below what is applied",
			func(in *Input) {
				// an earlier shrink to 1Gi is unapplied: the container still runs with 2Gi
				in.Current.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("1Gi")
				in.Current.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceMemory: q("2Gi")}}}}
				in.Usage = map[string]resource.Quantity{"app": q("1800Mi")}
			},
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("1536Mi") },
			Refused, "shrinks 2Gi -> 1536Mi but the container uses 1800Mi"},
		{"memory limit shrink above usage",
			func(in *Input) { in.Usage = map[string]resource.Quantity{"app": q("100Mi")} },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("1536Mi") },
			OK, "current usage 100Mi is below it"},
		{"beyond node allocatable", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("16") },
			Infeasible, "has only 8 allocatable"},
		{"capacity held by other pods", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("4") },
			Deferred, "n1 lacks 2 (would be Deferred); largest requests: ns/big 6"},
		{"memory limit shrink without restart", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = q("1536Mi") },
			Warn, "shrinks 2Gi -> 1536Mi"},
		{"RestartContainer policy",
			func(in *Input) {
				in.Current.Spec.Containers[0].ResizePolicy = []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceCPU, RestartPolicy: corev1.RestartContainer}}
			},
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			Warn, "container will restart"},
		{"RestartContainer with restartPolicy Never",
			func(in *Input) {
				in.Current.Spec.RestartPolicy = corev1.RestartPolicyNever
				in.Current.Spec.Containers[0].ResizePolicy = []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceCPU, RestartPolicy: corev1.RestartContainer}}
			},
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			Rejected, "restartPolicy is Never"},
		{"request above limit", nil,
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = q("3Gi") },
			Rejected, "memory request 3Gi exceeds its limit 2Gi"},
		{"node unknown",
			func(in *Input) { in.Node = nil; in.NodeErr = errors.New("nodes is forbidden") },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			Unknown, "node capacity not checked: nodes is forbidden"},
		{"pod not scheduled",
			func(in *Input) { in.Node = nil; in.Current.Spec.NodeName = "" },
			func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("2") },
			Unknown, "not assigned to a node yet"},
		{"no change", nil, func(*corev1.Pod) {}, OK, "nothing to resize"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := base()
			if tt.current != nil {
				tt.current(&in)
			}
			in.Desired = in.Current.DeepCopy()
			tt.desire(in.Desired)
			fs := Check(in)
			top, found := OK, false
			for _, f := range fs {
				if f.Level > top {
					top = f.Level
				}
				found = found || (f.Level == tt.want && strings.Contains(f.Text, tt.text))
			}
			if top != tt.want || !found {
				t.Fatalf("want level %d with %q, got top level %d:\n%+v", tt.want, tt.text, top, fs)
			}
			if _, ok := Verdict(fs); ok != (tt.want < Deferred) {
				t.Errorf("Verdict ok = %v for level %d", ok, tt.want)
			}
		})
	}
}

func TestApplyAndFromTemplate(t *testing.T) {
	cur := base().Current
	des, err := Apply(cur, "app", map[string]resource.Quantity{"cpu request": q("3"), "cpu limit": q("4")})
	if err != nil {
		t.Fatal(err)
	}
	r := des.Spec.Containers[0].Resources
	if r.Requests.Cpu().String() != "3" || r.Limits.Cpu().String() != "4" || cur.Spec.Containers[0].Resources.Requests.Cpu().String() != "1" {
		t.Fatalf("Apply: got %+v, original %+v", r, cur.Spec.Containers[0].Resources)
	}
	if _, err := Apply(cur, "nope", nil); err == nil {
		t.Error("Apply must fail for an unknown container")
	}
	if _, err := Apply(cur, "", nil); err == nil {
		t.Error("Apply must fail for pod-level resources the pod does not have")
	}

	tmpl := &corev1.PodSpec{Containers: []corev1.Container{
		{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: q("5")}}},
		{Name: "not-in-pod"},
	}}
	if got := FromTemplate(cur, tmpl).Spec.Containers[0].Resources.Requests.Cpu().String(); got != "5" {
		t.Errorf("FromTemplate cpu = %s, want 5", got)
	}
}

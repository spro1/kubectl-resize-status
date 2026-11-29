package collect

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/spro1/kubectl-resize-status/pkg/state"
)

func TestSnapshot(t *testing.T) {
	ctx := context.Background()
	s, err := Load("testdata/snapshot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	count := func(ns, node string) (n int) {
		s.EachPod(ctx, ns, node, func(*corev1.Pod) { n++ })
		return n
	}
	if count("", "") != 2 || count("shop", "") != 1 || count("", "worker-4") != 1 || count("shop", "worker-4") != 0 {
		t.Errorf("namespace/node filters are wrong: all=%d shop=%d worker-4=%d", count("", ""), count("shop", ""), count("", "worker-4"))
	}
	if _, err := s.Node(ctx, "worker-3"); err != nil {
		t.Error(err)
	}
	if _, err := s.Node(ctx, "worker-4"); err == nil {
		t.Error("worker-4 is not in the snapshot and must be an error")
	}
	if _, err := s.Pod(ctx, "batch", "api"); err == nil {
		t.Error("api is not in namespace batch")
	}
	pod, err := s.Pod(ctx, "", "api") // no namespace: found by name
	if err != nil {
		t.Fatal(err)
	}

	// The snapshot decodes far enough for the state package, including pod-level resources.
	r := state.Of(pod)
	if r.State != state.Pending || r.Reason != "Deferred" {
		t.Errorf("state = %s/%s, want Pending/Deferred", r.State, r.Reason)
	}
	var podLevel *state.Resource
	for i := range r.Resources {
		if r.Resources[i].Container == state.PodLevel {
			podLevel = &r.Resources[i]
		}
	}
	if podLevel == nil || podLevel.Desired != "4" || podLevel.Applied != "2" || !podLevel.Unfinished {
		t.Errorf("pod-level row = %+v, want desired 4, applied 2, unfinished", podLevel)
	}

	if _, err := Load("collect.go"); err == nil {
		t.Error("a file without pods or nodes must be an error")
	}
}

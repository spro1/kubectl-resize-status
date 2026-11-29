package render

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/spro1/kubectl-resize-status/pkg/capacity"
	"github.com/spro1/kubectl-resize-status/pkg/rules"
	"github.com/spro1/kubectl-resize-status/pkg/state"
)

// Run `go test ./pkg/render -update` after an intended output change, then review the diff.
var update = flag.Bool("update", false, "rewrite the golden files")

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) *metav1.Time { return &metav1.Time{Time: now.Add(-d)} }

func reports() []state.Report {
	return []state.Report{
		{Namespace: "shop", Pod: "api-7d9f", Node: "worker-3", QoS: "Burstable", State: state.Pending, Reason: "Deferred",
			Message: "Node didn't have enough resource: cpu", Since: ago(14 * time.Minute),
			Resources: []state.Resource{
				{Container: "app", Resource: "cpu request", Desired: "2", Allocated: "1", Applied: "1", Policy: "NotRequired", Unfinished: true},
				{Container: "app", Resource: "memory request", Desired: "4Gi", Allocated: "2Gi", Applied: "2Gi", Policy: "RestartContainer", Unfinished: true},
				{Container: "app", Resource: "memory limit", Desired: "8Gi", Allocated: "-", Applied: "8Gi", Policy: "RestartContainer"},
			}},
		{Namespace: "batch", Pod: "etl-0", Node: "worker-1", QoS: "Burstable", State: state.Pending, Reason: "Infeasible",
			Message: "Node didn't have enough capacity: memory", Since: ago(2 * time.Hour),
			Resources: []state.Resource{
				{Container: "worker", Resource: "memory request", Desired: "64Gi", Allocated: "8Gi", Applied: "8Gi", Policy: "NotRequired", Unfinished: true},
			}},
		{Namespace: "ml", Pod: "infer-5c", Node: "worker-2", QoS: "Burstable", State: state.Error, Reason: "Error",
			Message: "cannot decrease memory limits", Since: ago(3 * time.Minute),
			Resources: []state.Resource{
				{Container: "server", Resource: "memory limit", Desired: "6Gi", Allocated: "-", Applied: "8Gi", Policy: "NotRequired", Unfinished: true},
			}},
		{Namespace: "web", Pod: "front-1", State: state.NotObserved, Message: "kubelet has not observed the latest spec (generation 3, observed 2)"},
		{Namespace: "web", Pod: "front-2", Node: "worker-2", QoS: "Guaranteed", State: state.Done,
			Resources: []state.Resource{
				{Container: "app", Resource: "cpu request", Desired: "1", Allocated: "1", Applied: "1", Policy: "NotRequired"},
			}},
	}
}

func fits() []capacity.Fit {
	q := resource.MustParse
	return []capacity.Fit{
		{Resource: corev1.ResourceCPU, Allocatable: q("16"), Others: q("14600m"), Wants: q("2"), Free: q("1400m"), Lacks: q("600m"),
			Holders: []capacity.Holder{
				{Namespace: "batch", Pod: "report-gen-abc", Request: q("2"), Priority: 0},
				{Namespace: "batch", Pod: "etl-tmp-9x", Request: q("1"), Priority: 0},
			}},
		{Resource: corev1.ResourceMemory, Allocatable: q("32Gi"), Others: q("20Gi"), Wants: q("4Gi"), Free: q("12Gi"), Lacks: q("-8Gi")},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file (run with -update if intended)\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func TestGolden(t *testing.T) {
	for _, format := range []string{"", "wide", "json", "yaml"} {
		var b bytes.Buffer
		if err := List(&b, reports(), format, now); err != nil {
			t.Fatal(err)
		}
		golden(t, "list-"+map[string]string{"": "table"}[format]+format+".golden", b.Bytes())
	}

	var b bytes.Buffer
	if err := List(&b, nil, "", now); err != nil {
		t.Fatal(err)
	}
	golden(t, "list-empty.golden", b.Bytes())

	b.Reset()
	Explain(&b, reports()[0], fits(), nil, now)
	golden(t, "explain-deferred.golden", b.Bytes())

	b.Reset()
	Explain(&b, reports()[0], nil, errors.New(`nodes "worker-3" is forbidden`), now)
	golden(t, "explain-no-node-access.golden", b.Bytes())

	b.Reset()
	Explain(&b, reports()[2], nil, nil, now)
	golden(t, "explain-error.golden", b.Bytes())

	b.Reset()
	Preflight(&b, "Pod: shop/api-7d9f   Node: worker-3", []rules.Finding{
		{Level: rules.OK, Text: "only cpu and memory change"},
		{Level: rules.Unknown, Text: "kubelet config not checked"},
		{Level: rules.Warn, Text: "app: memory request: resizePolicy is RestartContainer (container will restart)"},
		{Level: rules.Deferred, Text: "cpu: worker-3 lacks 600m (would be Deferred)"},
	})
	golden(t, "preflight-deferred.golden", b.Bytes())

	if err := List(&b, nil, "bogus", now); err == nil {
		t.Error("an unknown output format must be an error")
	}
}

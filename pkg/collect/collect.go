// Package collect reads pods and nodes from a live cluster or from a snapshot file.
package collect

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/pager"
)

// Source is everything the commands read. An empty namespace or node means "any".
type Source interface {
	EachPod(ctx context.Context, namespace, node string, fn func(*corev1.Pod)) error
	Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error)
	Node(ctx context.Context, name string) (*corev1.Node, error)
	Now() time.Time // reference time for ages
}

type Cluster struct{ Client kubernetes.Interface }

func (c Cluster) EachPod(ctx context.Context, namespace, node string, fn func(*corev1.Pod)) error {
	opts := metav1.ListOptions{}
	if node != "" {
		opts.FieldSelector = "spec.nodeName=" + node
	}
	p := pager.New(pager.SimplePageFunc(func(o metav1.ListOptions) (runtime.Object, error) {
		return c.Client.CoreV1().Pods(namespace).List(ctx, o)
	}))
	return p.EachListItem(ctx, opts, func(obj runtime.Object) error {
		fn(obj.(*corev1.Pod))
		return nil
	})
}

func (c Cluster) Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return c.Client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

func (c Cluster) Node(ctx context.Context, name string) (*corev1.Node, error) {
	return c.Client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
}

func (Cluster) Now() time.Time { return time.Now() }

// Snapshot is the output of `kubectl get pods,nodes -A -o yaml` (or json), read offline.
type Snapshot struct {
	pods  []corev1.Pod
	nodes map[string]*corev1.Node
	taken time.Time
}

func Load(path string) (*Snapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := &Snapshot{nodes: map[string]*corev1.Node{}, taken: time.Now()}
	// shortcut: the file's mtime stands in for when the snapshot was taken, upgrade if copied files show wrong ages
	if fi, err := f.Stat(); err == nil {
		s.taken = fi.ModTime()
	}
	docs := yaml.NewYAMLReader(bufio.NewReader(f))
	for {
		doc, err := docs.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if err := s.add(doc); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if len(s.pods) == 0 && len(s.nodes) == 0 {
		return nil, fmt.Errorf("%s: no pods or nodes found; expected the output of `kubectl get pods,nodes -A -o yaml`", path)
	}
	return s, nil
}

func (s *Snapshot) add(raw []byte) error {
	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(raw, nil, nil)
	if err != nil {
		if runtime.IsMissingKind(err) || runtime.IsNotRegisteredError(err) {
			return nil // empty document or a kind we do not read
		}
		return err
	}
	switch o := obj.(type) {
	case *corev1.List:
		for _, item := range o.Items {
			if err := s.add(item.Raw); err != nil {
				return err
			}
		}
	case *corev1.PodList:
		s.pods = append(s.pods, o.Items...)
	case *corev1.NodeList:
		for i := range o.Items {
			s.nodes[o.Items[i].Name] = &o.Items[i]
		}
	case *corev1.Pod:
		s.pods = append(s.pods, *o)
	case *corev1.Node:
		s.nodes[o.Name] = o
	}
	return nil
}

func (s *Snapshot) EachPod(_ context.Context, namespace, node string, fn func(*corev1.Pod)) error {
	for i := range s.pods {
		p := &s.pods[i]
		if (namespace == "" || p.Namespace == namespace) && (node == "" || p.Spec.NodeName == node) {
			fn(p)
		}
	}
	return nil
}

func (s *Snapshot) Pod(_ context.Context, namespace, name string) (*corev1.Pod, error) {
	for i := range s.pods {
		if p := &s.pods[i]; p.Name == name && (namespace == "" || p.Namespace == namespace) {
			return p, nil
		}
	}
	return nil, fmt.Errorf("pod %q not found in snapshot", name)
}

func (s *Snapshot) Node(_ context.Context, name string) (*corev1.Node, error) {
	if n := s.nodes[name]; n != nil {
		return n, nil
	}
	return nil, fmt.Errorf("node %q not in snapshot", name)
}

func (s *Snapshot) Now() time.Time { return s.taken }

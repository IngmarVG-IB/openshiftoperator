/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package clusterid

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testClusterID    = "11111111-2222-3333-4444-555555555555"
	testNamespaceUID = "99999999-8888-7777-6666-555555555555"
)

// readerWith returns a reader over a kube-system namespace whose ClusterVersion reads
// answer with clusterVersion.
func readerWith(clusterVersion func(*unstructured.Unstructured) error) client.Reader {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: FallbackNamespace, UID: testNamespaceUID}}
	return fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(ns).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if u, ok := obj.(*unstructured.Unstructured); ok {
					return clusterVersion(u)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
}

func TestGet(t *testing.T) {
	resource := schema.GroupResource{Group: clusterVersionGVK.Group, Resource: "clusterversions"}
	unavailable := apierrors.NewServiceUnavailable("the API server is starting")
	for _, tt := range []struct {
		name    string
		answer  func(*unstructured.Unstructured) error
		want    string
		wantErr error
	}{
		{
			name: "OpenShift",
			answer: func(u *unstructured.Unstructured) error {
				return unstructured.SetNestedField(u.Object, testClusterID, "spec", "clusterID")
			},
			want: testClusterID,
		},
		{
			name:   "ClusterVersion without an id",
			answer: func(*unstructured.Unstructured) error { return nil },
			want:   testNamespaceUID,
		},
		{
			name:   "no ClusterVersion object",
			answer: func(*unstructured.Unstructured) error { return apierrors.NewNotFound(resource, "version") },
			want:   testNamespaceUID,
		},
		{
			name: "plain Kubernetes",
			answer: func(*unstructured.Unstructured) error {
				return &meta.NoKindMatchError{GroupKind: clusterVersionGVK.GroupKind()}
			},
			want: testNamespaceUID,
		},
		{
			name: "no permission to read ClusterVersion",
			answer: func(*unstructured.Unstructured) error {
				return apierrors.NewForbidden(resource, "version", errors.New("denied"))
			},
			want: testNamespaceUID,
		},
		{
			// Falling back here would give an OpenShift cluster another identity until the
			// next restart, and with it other ownership tags on every object.
			name:    "a transient failure is not the absence of a ClusterVersion",
			answer:  func(*unstructured.Unstructured) error { return unavailable },
			wantErr: unavailable,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvVar, "")
			var r Resolver
			got, err := r.Get(context.Background(), readerWith(tt.answer))
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Fatalf("Get = (%q, %v), want (%q, %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

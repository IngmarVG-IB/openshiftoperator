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

package controller

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	uddiv1alpha1 "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1"
)

func TestIgnoreBookkeeping(t *testing.T) {
	now := metav1.Now()
	later := metav1.NewTime(now.Add(time.Hour))
	record := func(change func(*uddiv1alpha1.Record)) client.Object {
		r := &uddiv1alpha1.Record{ObjectMeta: metav1.ObjectMeta{Name: "r", ResourceVersion: "1"}}
		r.Status.ID, r.Status.LastSyncTime = "dns/record/1", &now
		change(r)
		return r
	}
	subnet := func(change func(*uddiv1alpha1.Subnet)) client.Object {
		s := &uddiv1alpha1.Subnet{ObjectMeta: metav1.ObjectMeta{Name: "s", ResourceVersion: "1"}}
		change(s)
		return s
	}
	connection := func(change func(*uddiv1alpha1.Connection)) client.Object {
		c := &uddiv1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "c", ResourceVersion: "1"}}
		c.Status.LastVerifiedTime = &now
		change(c)
		return c
	}
	node := func(change func(*corev1.Node)) client.Object {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", ResourceVersion: "1"}}
		change(n)
		return n
	}
	service := func(change func(*corev1.Service)) client.Object {
		s := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "svc", ResourceVersion: "1"}}
		change(s)
		return s
	}
	ready := []metav1.Condition{{Type: uddiv1alpha1.ConditionReady, Status: metav1.ConditionTrue}}

	for _, tt := range []struct {
		name     string
		old, new client.Object
		want     bool
	}{
		{"record: only lastSyncTime", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.Status.LastSyncTime = "2", &later
		}), false},
		{"record: id", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.Status.ID = "2", "dns/record/2"
		}), true},
		{"record: conditions", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.Status.Conditions = "2", ready
		}), true},
		{"record: spec", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.Spec.Comment = "2", "new"
		}), true},
		{"record: annotation", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.Annotations = "2", map[string]string{"a": "b"}
		}), true},
		{"record: deletion", record(func(*uddiv1alpha1.Record) {}), record(func(r *uddiv1alpha1.Record) {
			r.ResourceVersion, r.DeletionTimestamp = "2", &later
		}), true},
		{"record: informer resync", record(func(*uddiv1alpha1.Record) {}), record(func(*uddiv1alpha1.Record) {}), true},
		{"subnet: only utilization", subnet(func(*uddiv1alpha1.Subnet) {}), subnet(func(s *uddiv1alpha1.Subnet) {
			s.ResourceVersion, s.Status.Utilization = "2", &uddiv1alpha1.Utilization{Used: "7"}
		}), false},
		{"subnet: address", subnet(func(*uddiv1alpha1.Subnet) {}), subnet(func(s *uddiv1alpha1.Subnet) {
			s.ResourceVersion, s.Status.Address = "2", "10.0.0.0"
		}), true},
		{"connection: only lastVerifiedTime", connection(func(*uddiv1alpha1.Connection) {}), connection(func(c *uddiv1alpha1.Connection) {
			c.ResourceVersion, c.Status.LastVerifiedTime = "2", &later
		}), false},
		{"connection: conditions", connection(func(*uddiv1alpha1.Connection) {}), connection(func(c *uddiv1alpha1.Connection) {
			c.ResourceVersion, c.Status.Conditions = "2", ready
		}), true},
		{"node: heartbeat", node(func(*corev1.Node) {}), node(func(n *corev1.Node) {
			n.ResourceVersion = "2"
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, LastHeartbeatTime: later}}
		}), false},
		{"node: address", node(func(*corev1.Node) {}), node(func(n *corev1.Node) {
			n.ResourceVersion = "2"
			n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}}
		}), true},
		{"node: label", node(func(*corev1.Node) {}), node(func(n *corev1.Node) {
			n.ResourceVersion, n.Labels = "2", map[string]string{"a": "b"}
		}), true},
		{"a kind it does not know", service(func(*corev1.Service) {}), service(func(s *corev1.Service) {
			s.ResourceVersion = "2"
		}), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ignoreBookkeeping().Update(event.UpdateEvent{ObjectOld: tt.old, ObjectNew: tt.new}); got != tt.want {
				t.Fatalf("Update = %v, want %v", got, tt.want)
			}
		})
	}
}

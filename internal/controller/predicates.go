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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	uddiv1alpha1 "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1"
	uddisync "github.com/IngmarVG-IB/openshiftoperator/internal/sync"
)

// ignoreBookkeeping drops update events in which nothing changed that a controller acts
// on. Every controller installs it for all of its watches.
//
// Each successful sync writes status.lastSyncTime (status.lastVerifiedTime on a
// Connection). Without this filter that write wakes the object's own controller, which
// reads Universal DDI again and writes a new time, and it wakes everything that depends on
// the object: an idle operator then uses its whole request rate limit, forever.
//
// Creates, deletes and the informer's periodic resync always pass, and so does an update of
// a kind withoutBookkeeping does not know.
func ignoreBookkeeping() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil ||
				e.ObjectOld.GetResourceVersion() == e.ObjectNew.GetResourceVersion() {
				return true
			}
			before, known := withoutBookkeeping(e.ObjectOld)
			if !known {
				return true
			}
			after, _ := withoutBookkeeping(e.ObjectNew)
			return !equality.Semantic.DeepEqual(before, after)
		},
	}
}

// withoutBookkeeping returns a copy of obj without the fields no controller acts on: the
// time of the last sync, the utilization counters copied from Universal DDI and, on a Node,
// everything but its metadata and addresses, which leaves out the kubelet's heartbeats. It
// reports false for a kind it does not know.
func withoutBookkeeping(obj client.Object) (client.Object, bool) {
	if node, ok := obj.(*corev1.Node); ok {
		out := &corev1.Node{ObjectMeta: *node.ObjectMeta.DeepCopy()}
		out.Status.Addresses = node.Status.Addresses
		clearVersion(out)
		return out, true
	}

	out := obj.DeepCopyObject().(client.Object)
	switch o := out.(type) {
	case *uddiv1alpha1.Connection:
		o.Status.LastVerifiedTime = nil
	case uddisync.StatusObject:
		o.StatusOf().LastSyncTime = nil
	default:
		return nil, false
	}
	switch o := out.(type) {
	case *uddiv1alpha1.IPSpace:
		o.Status.Utilization = nil
	case *uddiv1alpha1.AddressBlock:
		o.Status.Utilization = nil
	case *uddiv1alpha1.Subnet:
		o.Status.Utilization, o.Status.DHCPUtilization = nil, nil
	case *uddiv1alpha1.Range:
		o.Status.Utilization = nil
	}
	clearVersion(out)
	return out, true
}

// clearVersion removes the metadata that changes on every write.
func clearVersion(obj client.Object) {
	obj.SetResourceVersion("")
	obj.SetManagedFields(nil)
}

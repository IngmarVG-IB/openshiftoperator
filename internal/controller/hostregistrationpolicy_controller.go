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
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	uddiv1alpha1 "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1"
	uddiapply "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1/applyconfiguration/api/v1alpha1"
	"github.com/IngmarVG-IB/openshiftoperator/internal/hostreg"
	"github.com/IngmarVG-IB/openshiftoperator/internal/metal3api"
	"github.com/IngmarVG-IB/openshiftoperator/internal/nmstateapi"
	uddisync "github.com/IngmarVG-IB/openshiftoperator/internal/sync"
)

// maxSkipMessage is the longest message HostRegistrationPolicy.status.skipped[] accepts.
const maxSkipMessage = 512

// HostRegistrationPolicyReconciler turns a HostRegistrationPolicy into the Addresses and
// FixedAddresses described by DESIGN.md section 4.7: it views the selected Nodes (and,
// when available, their NodeNetworkState and the Metal3 BareMetalHosts) through
// internal/hostreg, calls hostreg.Compute, applies the resulting objects with server-side
// apply, releases registrations that are no longer wanted, and reports status.
type HostRegistrationPolicyReconciler struct {
	client.Client
	// Runtime carries the event recorder shared by every object-layer controller. Its
	// Client and Connection resolver are not used here: a HostRegistrationPolicy never
	// talks to Universal DDI directly, only through the Addresses and FixedAddresses it
	// manages.
	Runtime *uddisync.Runtime
	// NMStateAvailable reports whether the cluster serves the nmstate.io/v1beta1
	// NodeNetworkState API (nmstateapi.Available, checked once at manager startup).
	// When false, MAC resolution never reads NodeNetworkState even when a policy's
	// spec.macSource.nmstate.enabled is true.
	NMStateAvailable bool
	// Metal3Available reports whether the cluster serves the metal3.io/v1alpha1
	// BareMetalHost API (metal3api.Available, checked once at manager startup). When
	// false, MAC resolution never lists BareMetalHosts even when a policy's
	// spec.macSource.metal3.enabled is true.
	Metal3Available bool
}

// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=hostregistrationpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=hostregistrationpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=hostregistrationpolicies/finalizers,verbs=update
// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=addresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=fixedaddresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=uddi.infoblox.com,resources=ipspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=nmstate.io,resources=nodenetworkstates,verbs=get;list;watch
// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile brings the Addresses and FixedAddresses owned by one HostRegistrationPolicy
// into agreement with its selected Nodes, per DESIGN.md section 4.7.
//
//nolint:gocyclo // the loop is a single linear pipeline; splitting it hides the order.
func (r *HostRegistrationPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	policy := &uddiv1alpha1.HostRegistrationPolicy{}
	if err := r.Get(ctx, req.NamespacedName, policy); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !policy.GetDeletionTimestamp().IsZero() {
		// No finalizer on the policy: generated objects are owned by their Nodes (not
		// the policy) and keep their ownership tags, so they survive the policy going
		// away and can be re-adopted later.
		return ctrl.Result{}, nil
	}

	// Step 2: spaces. The policy's own, and every other IPSpace an additionalInterfaces
	// entry names in its spaceRef.
	space, spaces, err := r.resolveSpaces(ctx, policy)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Step 3: MAC source. An absent enabled switch means true, as the CRD defaults say.
	nmstateEnabled, metal3Enabled := true, true
	if e := policy.Spec.MACSource.NMState.Enabled; e != nil {
		nmstateEnabled = *e
	}
	if e := policy.Spec.MACSource.Metal3.Enabled; e != nil {
		metal3Enabled = *e
	}
	src := hostreg.MACSource{
		NodeAnnotation:   policy.Spec.MACSource.NodeAnnotation,
		NMState:          nmstateEnabled,
		NMStateAvailable: r.NMStateAvailable,
		NMStateInterface: policy.Spec.MACSource.NMState.Interface,
		Metal3:           metal3Enabled,
		Metal3Available:  r.Metal3Available,
		Metal3Namespace:  policy.Spec.MACSource.Metal3.Namespace,
	}

	// The BareMetalHosts are listed once per reconcile and shared by every Node. hw stays a
	// nil interface (not an empty Index) when Metal3 is not a source, which is how
	// hostreg.ResolveMAC and ResolveInterfaces know to leave it out.
	var hw hostreg.Metal3Hardware
	if src.UseMetal3() {
		hw, err = r.metal3Hardware(ctx, src.Metal3NamespaceOrDefault())
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	addrType := hostreg.AddressType(policy.Spec.AddressType)
	if addrType == "" {
		addrType = hostreg.AddressTypeInternal
	}

	// Step 4: Nodes.
	sel, err := nodeSelectorFor(policy)
	if err != nil {
		// A malformed selector cannot be fixed by retrying.
		log.Error(err, "invalid spec.selector")
		return ctrl.Result{}, nil
	}
	var nodeList corev1.NodeList
	if err := r.List(ctx, &nodeList, client.MatchingLabelsSelector{Selector: sel}); err != nil {
		return ctrl.Result{}, err
	}
	views := make([]hostreg.NodeView, 0, len(nodeList.Items))
	// nodeByName is the related object of a Registered event; a Node that is gone by the
	// time of a release has none.
	nodeByName := make(map[string]client.Object, len(nodeList.Items))
	for i := range nodeList.Items {
		node := &nodeList.Items[i]
		nodeByName[node.Name] = node
		view := hostreg.ViewNode(node, addrType, src, "")
		if view.OptOut || view.Invalid != "" {
			// The planner skips these without looking at a MAC or an interface.
			views = append(views, view)
			continue
		}

		// The NodeNetworkState is read once per Node, and only when something needs it: a
		// MAC the annotation did not supply, or an additional interface.
		var nns map[string]interface{}
		if src.UseNMState() && (view.MAC == "" || len(policy.Spec.AdditionalInterfaces) > 0) {
			nns, err = r.nodeNetworkState(ctx, node.Name)
			if err != nil {
				return ctrl.Result{}, err
			}
		}
		view = hostreg.ResolveMAC(view, src, nns, hw)
		view.Interfaces = hostreg.ResolveInterfaces(policy.Spec.AdditionalInterfaces, node, view.Hostname, nns, hw)
		views = append(views, view)
	}

	// Step 5: existing registrations.
	existing, err := r.listExisting(ctx, policy)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Step 6: plan.
	plan := hostreg.Compute(hostreg.PlanInput{Policy: policy, Nodes: views, Space: space, Spaces: spaces, Existing: existing})

	// Step 7: ensure.
	prior := make(map[registrationKey]hostreg.RegistrationState, len(existing))
	for _, e := range existing {
		prior[registrationKey{e.Kind, e.Name}] = e
	}
	// created counts objects that did not exist before this reconcile. The planner only
	// counts registrations it could observe, so these are added to pending below; without
	// that the first reconcile would report Ready with nothing registered and flap.
	created := int32(0)
	for _, d := range plan.Ensure {
		old, existed := prior[registrationKey{d.Kind, d.Name}]
		if existed && old.Address != d.Address() {
			// The Node has another address now, and spec.address is immutable. Delete the
			// old registration and let the watch on it create the new one once it is gone,
			// as DNSPublishPolicy does for a Record that moves to another zone. Applying
			// over it would fail forever and hold up every Node after this one.
			log.Info("replacing a registration whose address changed", "kind", d.Kind, "name", d.Name,
				"from", old.Address, "to", d.Address())
			if err := r.deleteRegistration(ctx, policy.Namespace, hostreg.Release{Name: d.Name, Kind: d.Kind}); err != nil {
				return ctrl.Result{}, err
			}
			if old.Ready {
				plan.Registered--
				plan.Pending++
			}
			continue
		}
		obj, err := desiredRegistrationApplyConfiguration(policy, d)
		if err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Apply(ctx, obj, client.FieldOwner(hostreg.FieldManager), client.ForceOwnership); err != nil {
			return ctrl.Result{}, fmt.Errorf("applying %s %s: %w", d.Kind, d.Name, err)
		}
		if !existed {
			created++
			r.Runtime.Eventf(policy, nodeByName[d.Node.Name], corev1.EventTypeNormal, "Registered", uddisync.ActionRegister,
				"registered %s %s for Node %s%s", d.Kind, d.Name, d.Node.Name, interfaceSuffix(d.Interface))
		}
	}

	// Step 8: release.
	for _, rel := range plan.Release {
		if err := r.deleteRegistration(ctx, policy.Namespace, rel); err != nil {
			return ctrl.Result{}, err
		}
		r.Runtime.Eventf(policy, nil, corev1.EventTypeNormal, "Released", uddisync.ActionRelease,
			"released %s %s for Node %s%s", rel.Kind, rel.Name, rel.Node.Name, interfaceSuffix(rel.Interface))
	}

	r.emitSkipEvents(policy, plan.Skips)

	// Step 9: status.
	policy.Status.ObservedGeneration = policy.Generation
	pending := plan.Pending + created
	policy.Status.Registered = plan.Registered
	policy.Status.Pending = pending
	policy.Status.Skipped = toSkippedNodes(plan.Skips)

	cond := metav1.Condition{Type: uddiv1alpha1.ConditionReady, ObservedGeneration: policy.Generation}
	notReady := spacesNotReady(space, spaces)
	switch {
	case len(notReady) > 0:
		cond.Status = metav1.ConditionFalse
		cond.Reason = uddiv1alpha1.ReasonSpaceNotReady
		msgs := make([]string, 0, len(notReady))
		for _, name := range notReady {
			msgs = append(msgs, fmt.Sprintf("space %s has no status.id yet", name))
		}
		cond.Message = strings.Join(msgs, "; ")
	case pending > 0:
		cond.Status = metav1.ConditionFalse
		cond.Reason = uddiv1alpha1.ReasonRegistrationsPending
		cond.Message = fmt.Sprintf("%d pending", pending)
	default:
		cond.Status = metav1.ConditionTrue
		cond.Reason = uddiv1alpha1.ReasonRegistered
		cond.Message = fmt.Sprintf("%d registered", plan.Registered)
	}
	meta.SetStatusCondition(&policy.Status.Conditions, cond)

	if err := r.Status().Update(ctx, policy); err != nil {
		if apierrors.IsConflict(err) {
			// Another writer won the race. The next pass sees the fresh object.
			log.V(1).Info("conflict while writing the HostRegistrationPolicy status, requeueing")
			return ctrl.Result{RequeueAfter: uddisync.RequeueSoon}, nil
		}
		return ctrl.Result{}, err
	}

	if cond.Status != metav1.ConditionTrue {
		return ctrl.Result{RequeueAfter: requeueNotReady}, nil
	}
	// Ready: rely on watches (Nodes, NodeNetworkStates, owned Addresses/FixedAddresses
	// and the IPSpace) rather than polling.
	return ctrl.Result{}, nil
}

// resolveSpace reads the IPSpace CR called name in the policy's namespace and builds the
// hostreg.SpaceState the planner needs. A missing CR is Ready: false, per DESIGN.md
// section 4.7 step 2.
func (r *HostRegistrationPolicyReconciler) resolveSpace(ctx context.Context, namespace, name string) (hostreg.SpaceState, error) {
	var space uddiv1alpha1.IPSpace
	switch err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &space); {
	case apierrors.IsNotFound(err):
		return hostreg.SpaceState{Name: name}, nil
	case err != nil:
		return hostreg.SpaceState{}, err
	default:
		return hostreg.SpaceState{Name: name, Ready: space.Status.ID != ""}, nil
	}
}

// resolveSpaces resolves the policy's own IPSpace and every other IPSpace its
// additionalInterfaces entries name in their spaceRef (hostreg.AdditionalSpaceNames),
// keyed by name.
func (r *HostRegistrationPolicyReconciler) resolveSpaces(ctx context.Context, policy *uddiv1alpha1.HostRegistrationPolicy) (hostreg.SpaceState, map[string]hostreg.SpaceState, error) {
	space, err := r.resolveSpace(ctx, policy.Namespace, policy.Spec.SpaceRef.Name)
	if err != nil {
		return hostreg.SpaceState{}, nil, err
	}
	names := hostreg.AdditionalSpaceNames(policy)
	if len(names) == 0 {
		return space, nil, nil
	}
	spaces := make(map[string]hostreg.SpaceState, len(names))
	for _, name := range names {
		st, err := r.resolveSpace(ctx, policy.Namespace, name)
		if err != nil {
			return hostreg.SpaceState{}, nil, err
		}
		spaces[name] = st
	}
	return space, spaces, nil
}

// spacesNotReady names, sorted, the IPSpaces the policy depends on that are missing or have
// no status.id yet.
func spacesNotReady(space hostreg.SpaceState, spaces map[string]hostreg.SpaceState) []string {
	var out []string
	if !space.Ready {
		out = append(out, space.Name)
	}
	for name, st := range spaces {
		if !st.Ready {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// nodeNetworkState reads the status.currentState of the NodeNetworkState named after node
// (as unstructured data, per DESIGN.md 4.7 step 3). A Node with no NodeNetworkState, or one
// without a currentState yet, gives a nil map and no error: the caller's Node keeps whatever
// MAC (if any) it already had.
func (r *HostRegistrationPolicyReconciler) nodeNetworkState(ctx context.Context, nodeName string) (map[string]interface{}, error) {
	nns := &unstructured.Unstructured{}
	nns.SetGroupVersionKind(nmstateapi.GVK)
	switch err := r.Get(ctx, client.ObjectKey{Name: nodeName}, nns); {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	}

	cs, ok := nmstateapi.CurrentState(nns)
	if !ok {
		return nil, nil
	}
	return cs, nil
}

// metal3Hardware lists the BareMetalHosts in namespace (as unstructured data, per DESIGN.md
// 4.7 milestone 7) and indexes them for the MAC lookups. A cluster that stopped serving the
// BareMetalHost API since startup gives a nil answer and no error, like a Node without a
// NodeNetworkState: there is simply no Metal3 inventory to ask.
func (r *HostRegistrationPolicyReconciler) metal3Hardware(ctx context.Context, namespace string) (hostreg.Metal3Hardware, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(metal3api.ListGVK)
	if err := r.List(ctx, list, client.InNamespace(namespace)); err != nil {
		if meta.IsNoMatchError(err) {
			logf.Log.WithName("hostregistrationpolicy").Info("the BareMetalHost API is no longer served, ignoring Metal3 as a MAC source")
			return nil, nil
		}
		return nil, fmt.Errorf("listing BareMetalHosts in %s: %w", namespace, err)
	}
	return metal3api.NewIndex(list.Items), nil
}

// interfaceSuffix is the " interface <name>" an event appends for the registration of an
// additional interface, and nothing for a Node's primary registration.
func interfaceSuffix(iface string) string {
	if iface == "" {
		return ""
	}
	return " interface " + iface
}

// listExisting lists the Addresses and FixedAddresses this policy already owns
// (carrying its LabelPolicy label) and builds the hostreg.RegistrationState list the
// planner needs, per DESIGN.md section 4.7 step 5.
func (r *HostRegistrationPolicyReconciler) listExisting(ctx context.Context, policy *uddiv1alpha1.HostRegistrationPolicy) ([]hostreg.RegistrationState, error) {
	var addrList uddiv1alpha1.AddressList
	if err := r.List(ctx, &addrList, client.InNamespace(policy.Namespace),
		client.MatchingLabels{hostreg.LabelPolicy: policy.Name}); err != nil {
		return nil, err
	}
	var fixedList uddiv1alpha1.FixedAddressList
	if err := r.List(ctx, &fixedList, client.InNamespace(policy.Namespace),
		client.MatchingLabels{hostreg.LabelPolicy: policy.Name}); err != nil {
		return nil, err
	}

	out := make([]hostreg.RegistrationState, 0, len(addrList.Items)+len(fixedList.Items))
	for i := range addrList.Items {
		a := &addrList.Items[i]
		out = append(out, registrationStateOf(a.Name, hostreg.KindAddress, a.Labels, a.Spec.Address, a.Status.Conditions))
	}
	for i := range fixedList.Items {
		f := &fixedList.Items[i]
		out = append(out, registrationStateOf(f.Name, hostreg.KindFixedAddress, f.Labels, f.Spec.Address, f.Status.Conditions))
	}
	return out, nil
}

// registrationStateOf builds one hostreg.RegistrationState from a generated object's
// name, kind, labels (node and interface), spec.address and Ready condition.
func registrationStateOf(name string, kind hostreg.RegistrationKind, lbls map[string]string, address string, conditions []metav1.Condition) hostreg.RegistrationState {
	st := hostreg.RegistrationState{Name: name, Kind: kind, Node: lbls[hostreg.LabelNode], Interface: lbls[hostreg.LabelInterface], Address: address}
	if cond := meta.FindStatusCondition(conditions, uddiv1alpha1.ConditionReady); cond != nil {
		st.Ready = cond.Status == metav1.ConditionTrue
		if !st.Ready {
			st.Reason = cond.Reason
			st.Message = cond.Message
		}
	}
	return st
}

// registrationKey identifies one generated object by kind and name, used to tell
// whether an Ensure entry already existed before this reconcile (kind matters because
// releasing an Address and ensuring a FixedAddress under the same name is a kind
// change, not a no-op).
type registrationKey struct {
	Kind hostreg.RegistrationKind
	Name string
}

// desiredRegistrationApplyConfiguration builds the server-side apply configuration of
// the Address or FixedAddress a DesiredRegistration is applied as: name, namespace,
// labels, annotations, the Node as controller owner, and the spec. The ownerReference
// points at the Node by hand (apiVersion v1, kind Node) rather than through the scheme
// helper: a cluster-scoped Node owning a namespaced Address or FixedAddress is a case
// Kubernetes garbage collection supports, per DESIGN.md section 4.7.
func desiredRegistrationApplyConfiguration(
	policy *uddiv1alpha1.HostRegistrationPolicy,
	d hostreg.DesiredRegistration,
) (runtime.ApplyConfiguration, error) {
	owner := controllerReference("v1", "Node", d.Node.Name, d.Node.UID, false)

	switch d.Kind {
	case hostreg.KindFixedAddress:
		if d.FixedAddressSpec == nil {
			return nil, fmt.Errorf("desired FixedAddress %s has no spec", d.Name)
		}
		spec, err := specApplyConfiguration[uddiapply.FixedAddressSpecApplyConfiguration](*d.FixedAddressSpec)
		if err != nil {
			return nil, err
		}
		return uddiapply.FixedAddress(d.Name, policy.Namespace).
			WithLabels(d.Labels).
			WithAnnotations(d.Annotations).
			WithOwnerReferences(owner).
			WithSpec(spec), nil
	case hostreg.KindAddress:
		if d.AddressSpec == nil {
			return nil, fmt.Errorf("desired Address %s has no spec", d.Name)
		}
		spec, err := specApplyConfiguration[uddiapply.AddressSpecApplyConfiguration](*d.AddressSpec)
		if err != nil {
			return nil, err
		}
		return uddiapply.Address(d.Name, policy.Namespace).
			WithLabels(d.Labels).
			WithAnnotations(d.Annotations).
			WithOwnerReferences(owner).
			WithSpec(spec), nil
	default:
		return nil, fmt.Errorf("unknown registration kind %q", d.Kind)
	}
}

// deleteRegistration deletes the Address or FixedAddress a Release names, ignoring
// NotFound.
func (r *HostRegistrationPolicyReconciler) deleteRegistration(ctx context.Context, namespace string, rel hostreg.Release) error {
	var obj client.Object
	switch rel.Kind {
	case hostreg.KindFixedAddress:
		obj = &uddiv1alpha1.FixedAddress{ObjectMeta: metav1.ObjectMeta{Name: rel.Name, Namespace: namespace}}
	case hostreg.KindAddress:
		obj = &uddiv1alpha1.Address{ObjectMeta: metav1.ObjectMeta{Name: rel.Name, Namespace: namespace}}
	default:
		return fmt.Errorf("unknown registration kind %q", rel.Kind)
	}
	if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// nodeSelectorFor converts spec.selector to a labels.Selector. A nil selector means
// "every Node in the cluster", the opposite of what metav1.LabelSelectorAsSelector(nil)
// returns (labels.Nothing()), matching serviceSelectorFor and selectorFor.
func nodeSelectorFor(policy *uddiv1alpha1.HostRegistrationPolicy) (labels.Selector, error) {
	if policy.Spec.Selector == nil {
		return labels.Everything(), nil
	}
	return metav1.LabelSelectorAsSelector(policy.Spec.Selector)
}

// toSkippedNodes converts already-sorted skips into the status field, capped at
// HostRegistrationPolicyStatus.Skipped's own MaxItems.
func toSkippedNodes(skips []hostreg.Skip) []uddiv1alpha1.SkippedNode {
	if len(skips) == 0 {
		return nil
	}
	if len(skips) > maxSkipped {
		skips = skips[:maxSkipped]
	}
	out := make([]uddiv1alpha1.SkippedNode, 0, len(skips))
	for _, sk := range skips {
		msg := sk.Message
		if len(msg) > maxSkipMessage {
			msg = msg[:maxSkipMessage-3] + "..."
		}
		out = append(out, uddiv1alpha1.SkippedNode{
			Node:    sk.Node.Name,
			Reason:  string(sk.Reason),
			Message: msg,
		})
	}
	return out
}

// emitSkipEvents records one Warning "Skipped" event per distinct skip reason present
// this reconcile, with a count and up to three example Nodes, mirroring
// IPAllocationPolicyReconciler.emitSkipEvents.
func (r *HostRegistrationPolicyReconciler) emitSkipEvents(policy *uddiv1alpha1.HostRegistrationPolicy, skips []hostreg.Skip) {
	if len(skips) == 0 || r.Runtime == nil || r.Runtime.Recorder == nil {
		return
	}

	byReason := make(map[hostreg.SkipReason][]hostreg.Skip, len(skips))
	for _, sk := range skips {
		byReason[sk.Reason] = append(byReason[sk.Reason], sk)
	}
	reasons := make([]string, 0, len(byReason))
	for reason := range byReason {
		reasons = append(reasons, string(reason))
	}
	sort.Strings(reasons)
	for _, reasonStr := range reasons {
		reason := hostreg.SkipReason(reasonStr)
		list := byReason[reason]
		examples := exampleNodes(list, maxSkipExamples)
		r.Runtime.Eventf(policy, nil, corev1.EventTypeWarning, "Skipped", uddisync.ActionRegister,
			"%d node(s) skipped: %s (e.g. %s)", len(list), reason, strings.Join(examples, ", "))
	}
}

// exampleNodes returns up to max distinct Node references from skips, in order.
func exampleNodes(skips []hostreg.Skip, max int) []string {
	seen := make(map[string]bool, max)
	out := make([]string, 0, max)
	for _, sk := range skips {
		s := sk.Node.String() + interfaceSuffix(sk.Interface)
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) == max {
			break
		}
	}
	return out
}

// enqueueClusterHostRegistrationPolicies maps a changed Node, NodeNetworkState or
// BareMetalHost onto every HostRegistrationPolicy in the cluster: Nodes carry no namespace
// to match against, a BareMetalHost's namespace is only matched against each policy's
// macSource.metal3.namespace by the reconcile, and a policy's selector is not evaluated
// here, so the change simply wakes every policy, which then decides for itself whether the
// object is still relevant.
func enqueueClusterHostRegistrationPolicies(c client.Client) handler.MapFunc {
	return func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list uddiv1alpha1.HostRegistrationPolicyList
		if err := c.List(ctx, &list); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
		return out
	}
}

// enqueueForHostRegistrationPolicyLabel maps a changed Address or FixedAddress carrying
// the policy label straight to the one HostRegistrationPolicy that owns it, without a
// List call.
func enqueueForHostRegistrationPolicyLabel() handler.MapFunc {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		policy := obj.GetLabels()[hostreg.LabelPolicy]
		if policy == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: policy}}}
	}
}

// hostRegistrationSpaceNames lists the IPSpace names a policy depends on: its spaceRef and
// the spaceRef of every additionalInterfaces entry that sets one.
func hostRegistrationSpaceNames(p *uddiv1alpha1.HostRegistrationPolicy) []string {
	refs := make([]*uddiv1alpha1.ObjectRef, 0, 1+len(p.Spec.AdditionalInterfaces))
	refs = append(refs, &p.Spec.SpaceRef)
	for i := range p.Spec.AdditionalInterfaces {
		refs = append(refs, p.Spec.AdditionalInterfaces[i].SpaceRef)
	}
	return RefNames(refs...)
}

// bareMetalHostMACInputsChanged lets a BareMetalHost update through only when something the
// MAC lookups read changed, spec.bootMACAddress or status.hardware. A BareMetalHost's status
// otherwise changes all the time (provisioning state, heartbeat timestamps), and every one of
// those changes would wake every HostRegistrationPolicy in the cluster. Creates and deletes
// always pass.
func bareMetalHostMACInputsChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return !reflect.DeepEqual(bareMetalHostMACInputs(e.ObjectOld), bareMetalHostMACInputs(e.ObjectNew))
		},
	}
}

// bareMetalHostMACInputs returns the parts of a BareMetalHost the MAC lookups read.
func bareMetalHostMACInputs(obj client.Object) []interface{} {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	boot, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "bootMACAddress")
	hardware, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "hardware")
	return []interface{}{boot, hardware}
}

// SetupWithManager registers the controller, the dependency index on every spaceRef, and the
// watches DESIGN.md section 4.7 lists: Nodes and (when the APIs are present)
// NodeNetworkStates and Metal3 BareMetalHosts mapped to every HostRegistrationPolicy in the
// cluster, owned Addresses and FixedAddresses mapped to their policy, and the IPSpaces
// through the dependency index.
func (r *HostRegistrationPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	ctx := context.Background()

	if err := RegisterDependencyIndex(ctx, mgr, &uddiv1alpha1.HostRegistrationPolicy{}, func(o client.Object) []string {
		return hostRegistrationSpaceNames(o.(*uddiv1alpha1.HostRegistrationPolicy))
	}); err != nil {
		return err
	}

	newPolicyList := func() client.ObjectList { return &uddiv1alpha1.HostRegistrationPolicyList{} }
	toClusterPolicies := handler.EnqueueRequestsFromMapFunc(enqueueClusterHostRegistrationPolicies(mgr.GetClient()))
	toOwningPolicy := handler.EnqueueRequestsFromMapFunc(enqueueForHostRegistrationPolicyLabel())

	bldr := ctrl.NewControllerManagedBy(mgr).
		For(&uddiv1alpha1.HostRegistrationPolicy{}).
		Watches(&corev1.Node{}, toClusterPolicies).
		Watches(&uddiv1alpha1.Address{}, toOwningPolicy).
		Watches(&uddiv1alpha1.FixedAddress{}, toOwningPolicy).
		Watches(
			&uddiv1alpha1.IPSpace{},
			handler.EnqueueRequestsFromMapFunc(EnqueueForIndex(mgr.GetClient(), IndexDependencyRefs, newPolicyList)),
		)

	if r.NMStateAvailable {
		nns := &unstructured.Unstructured{}
		nns.SetGroupVersionKind(nmstateapi.GVK)
		bldr = bldr.Watches(nns, toClusterPolicies)
	}
	if r.Metal3Available {
		// The BareMetalHost namespace is per policy (macSource.metal3.namespace), so the
		// watch maps to every policy, like Nodes do, and the reconcile decides whether the
		// host matters.
		bmh := &unstructured.Unstructured{}
		bmh.SetGroupVersionKind(metal3api.GVK)
		bldr = bldr.Watches(bmh, toClusterPolicies, builder.WithPredicates(bareMetalHostMACInputsChanged()))
	}

	return bldr.Named("hostregistrationpolicy").Complete(r)
}

package e2e

import (
	"context"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	opv1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// Helpers shared by the lifecycle stages of the K8s and REST walkthroughs
// (federation expiry, renewal, and deletion of the resources of a LOCKED federation).

// lifecycleTimeout bounds every wait of the lifecycle stages.
const lifecycleTimeout = 3 * time.Minute

// expireHostFederation makes the HOST Federation expire in a few seconds, as if its validity
// window were over. The new date is only seen at the next reconcile, so the status update is
// followed by an annotation that triggers one (opg.ewbi.katalis.com/get-health-info=required:
// on a HOST federation it only logs). The controller then requeues for the expiry date and
// sets the federation LOCKED by itself.
func expireHostFederation(t *testing.T, ctx context.Context, c client.Client, key client.ObjectKey) {
	t.Helper()
	expiry := metav1.NewTime(time.Now().UTC().Add(15 * time.Second))
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fed := &opv1beta1.Federation{}
		if err := c.Get(ctx, key, fed); err != nil {
			return err
		}
		fed.Status.FederationExpiryDate = expiry
		return c.Status().Update(ctx, fed)
	})
	if err != nil {
		t.Fatalf("setting the expiry date of HOST Federation %s: %v", key, err)
	}
	setAnnotation(t, ctx, c, key, opv1beta1.GetHealthInfoAnnotation, "required")
	t.Logf("HOST Federation %s expires at %s.", key, expiry.Format(time.RFC3339))
}

// setAnnotation sets an annotation on a Federation.
func setAnnotation(t *testing.T, ctx context.Context, c client.Client, key client.ObjectKey, name, value string) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fed := &opv1beta1.Federation{}
		if err := c.Get(ctx, key, fed); err != nil {
			return err
		}
		if fed.Annotations == nil {
			fed.Annotations = map[string]string{}
		}
		fed.Annotations[name] = value
		return c.Update(ctx, fed)
	})
	if err != nil {
		t.Fatalf("setting annotation %s=%s on Federation %s: %v", name, value, key, err)
	}
}

// waitFederationState waits for a Federation to reach a state.
func waitFederationState(t *testing.T, ctx context.Context, c client.Client, key client.ObjectKey, label string, state opv1beta1.FederationState) *opv1beta1.Federation {
	t.Helper()
	fed := &opv1beta1.Federation{}
	fed.Name, fed.Namespace = key.Name, key.Namespace
	waitForCondition(t, ctx, c, fed, label+" (state "+string(state)+")", func() bool {
		return fed.Status.State == state
	}, lifecycleTimeout)
	return fed
}

// renewFromGuest asks the guest to renew its Federation (opg.ewbi.katalis.com/renew-federation=required)
// and waits for both sides to be AVAILABLE again, with an expiry date in the future.
func renewFromGuest(t *testing.T, ctx context.Context, partneropClient, originatingopClient client.Client, guestKey, hostKey client.ObjectKey) {
	t.Helper()
	setAnnotation(t, ctx, originatingopClient, guestKey, opv1beta1.FederationRenewalAnnotation, "required")
	t.Logf("Renewal requested on GUEST Federation %s.", guestKey)

	host := waitFederationState(t, ctx, partneropClient, hostKey, "HOST federation/"+hostKey.Name, opv1beta1.FederationStateAvailable)
	if !host.Status.FederationExpiryDate.After(time.Now().Add(time.Hour)) {
		t.Fatalf("HOST Federation renewed but its expiry date is %s", host.Status.FederationExpiryDate.Format(time.RFC3339))
	}
	guest := waitFederationState(t, ctx, originatingopClient, guestKey, "GUEST federation/"+guestKey.Name, opv1beta1.FederationStateAvailable)
	waitForCondition(t, ctx, originatingopClient, guest, "GUEST federation/"+guestKey.Name+" (renewal done)", func() bool {
		return guest.Annotations[opv1beta1.FederationRenewalAnnotation] != "required"
	}, lifecycleTimeout)
	t.Logf("Federation renewed: HOST expiry %s, GUEST state %s.", host.Status.FederationExpiryDate.Format(time.RFC3339), guest.Status.State)
}

// deleteAndWait deletes an object and waits for it to be gone (finalizers included).
func deleteAndWait(t *testing.T, ctx context.Context, c client.Client, obj client.Object, label string) {
	t.Helper()
	if err := c.Delete(ctx, obj); err != nil {
		t.Fatalf("deleting %s: %v", label, err)
	}
	waitForDeletion(t, ctx, c, obj, label, lifecycleTimeout)
	t.Logf("%s deleted.", label)
}

// waitNoObject waits until no object of the list matches the predicate.
func waitNoObject(t *testing.T, ctx context.Context, c client.Client, list client.ObjectList, namespace, label string, predicate func(obj client.Object) bool) {
	t.Helper()
	deadline := time.Now().Add(lifecycleTimeout)
	for {
		if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
			t.Fatalf("listing %s: %v", label, err)
		}
		items, err := apimeta.ExtractList(list)
		if err != nil {
			t.Fatalf("extracting list items for %s: %v", label, err)
		}
		found := false
		for _, item := range items {
			if obj, ok := item.(client.Object); ok && predicate(obj) {
				found = true
				break
			}
		}
		if !found {
			t.Logf("%s is gone.", label)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s to be deleted", lifecycleTimeout, label)
		}
		t.Logf("polling %s deletion...", label)
		time.Sleep(pollInterval)
	}
}

// federationResourceKind is a kind of resource that belongs to a federation (through its
// spec.federationContextId), listed in deletion order by federationResourceKinds.
type federationResourceKind struct {
	kind string
	list func() client.ObjectList
	fcid func(client.Object) string
}

// federationResourceKinds are the resources of a federation, dependents first.
var federationResourceKinds = []federationResourceKind{
	{"ConsumptionMonitoring", func() client.ObjectList { return &opv1beta1.ConsumptionMonitoringList{} },
		func(o client.Object) string { return o.(*opv1beta1.ConsumptionMonitoring).Spec.FederationContextId }},
	{"ApplicationDeployment", func() client.ObjectList { return &opv1beta1.ApplicationDeploymentList{} },
		func(o client.Object) string { return o.(*opv1beta1.ApplicationDeployment).Spec.FederationContextId }},
	{"ApplicationOnboarding", func() client.ObjectList { return &opv1beta1.ApplicationOnboardingList{} },
		func(o client.Object) string { return o.(*opv1beta1.ApplicationOnboarding).Spec.FederationContextId }},
	{"Artefact", func() client.ObjectList { return &opv1beta1.ArtefactList{} },
		func(o client.Object) string { return o.(*opv1beta1.Artefact).Spec.FederationContextId }},
	{"Image", func() client.ObjectList { return &opv1beta1.ImageList{} },
		func(o client.Object) string { return o.(*opv1beta1.Image).Spec.FederationContextId }},
	{"AvailabilityZone", func() client.ObjectList { return &opv1beta1.AvailabilityZoneList{} },
		func(o client.Object) string { return o.(*opv1beta1.AvailabilityZone).Spec.FederationContextId }},
}

// objectsOf lists the objects of a kind that belong to the federation fcid.
func objectsOf(t *testing.T, ctx context.Context, c client.Client, k federationResourceKind, namespace, fcid string) []client.Object {
	t.Helper()
	list := k.list()
	if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
		t.Fatalf("listing %s: %v", k.kind, err)
	}
	items, err := apimeta.ExtractList(list)
	if err != nil {
		t.Fatalf("extracting %s items: %v", k.kind, err)
	}
	var out []client.Object
	for _, item := range items {
		if obj, ok := item.(client.Object); ok && k.fcid(obj) == fcid {
			out = append(out, obj)
		}
	}
	return out
}

// deleteFederationResources deletes, dependents first, every resource of the federation fcid
// in namespace and waits for each of them to be gone. It returns how many it deleted.
func deleteFederationResources(t *testing.T, ctx context.Context, c client.Client, namespace, fcid string) int {
	t.Helper()
	n := 0
	for _, k := range federationResourceKinds {
		for _, obj := range objectsOf(t, ctx, c, k, namespace, fcid) {
			deleteAndWait(t, ctx, c, obj, k.kind+"/"+obj.GetName())
			n++
		}
	}
	return n
}

// waitFederationResourcesGone waits until no resource of the federation fcid is left in namespace.
func waitFederationResourcesGone(t *testing.T, ctx context.Context, c client.Client, namespace, fcid string) {
	t.Helper()
	for _, k := range federationResourceKinds {
		k := k
		waitNoObject(t, ctx, c, k.list(), namespace, k.kind+" of federation "+fcid, func(o client.Object) bool {
			return k.fcid(o) == fcid
		})
	}
}

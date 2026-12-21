package e2e

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	opv1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// TestRestFederationCleanupWhileLocked runs after TestRestFederationWalkthrough (and after the
// workflow has checked where its resources were created): it finds the REST GUEST federation
// left by the walkthrough, makes it expire on the host and deletes everything from the guest.
//
// A LOCKED federation must not keep its resources stuck in Terminating, and the deletions must
// reach the host: the HOST resources and the HOST federation are deleted by the partnerop API
// (allowed by the host delete protection policy for the release service account).
func TestRestFederationCleanupWhileLocked(t *testing.T) {
	if os.Getenv("E2E_PARTNEROP_API_URL") == "" {
		t.Skip("E2E_PARTNEROP_API_URL is not set: not a REST e2e environment")
	}
	ctx := context.Background()
	guestNS := getenv("E2E_ORIGINATINGOP_NAMESPACE", "originatingop")
	hostNS := getenv("E2E_PARTNEROP_NAMESPACE", "partnerop")
	if getenvBool(t, "E2E_CLUSTER_WIDE") {
		hostNS = "" // the HOST federation is in a fedrest-<id> namespace: look everywhere
	}
	partneropClient := buildClient(t, getenv("E2E_PARTNEROP_CONTEXT", "kind-partnerop"))
	originatingopClient := buildClient(t, getenv("E2E_ORIGINATINGOP_CONTEXT", "kind-originatingop"))

	// The REST GUEST federation of the walkthrough.
	guestList := &opv1beta1.FederationList{}
	if err := originatingopClient.List(ctx, guestList, client.InNamespace(guestNS)); err != nil {
		t.Fatalf("listing the GUEST federations: %v", err)
	}
	var guest *opv1beta1.Federation
	for i := range guestList.Items {
		f := &guestList.Items[i]
		if f.Spec.FederationData != nil && f.Spec.FederationData.RelationType == string(opv1beta1.FederationRelationGuest) &&
			strings.EqualFold(f.Spec.FederationData.TechnologyType, string(opv1beta1.FederationTechnologyRest)) &&
			f.Status.FederationContextId != "" {
			if guest != nil {
				t.Fatalf("more than one REST GUEST federation in namespace %s", guestNS)
			}
			guest = f
		}
	}
	if guest == nil {
		t.Fatalf("no REST GUEST federation in namespace %s: run TestRestFederationWalkthrough first", guestNS)
	}
	fcid := guest.Status.FederationContextId
	guestKey := client.ObjectKeyFromObject(guest)

	found := findObject(t, ctx, partneropClient, &opv1beta1.FederationList{}, hostNS, "HOST Federation "+fcid,
		func(o client.Object) bool {
			f := o.(*opv1beta1.Federation)
			return f.Spec.FederationData != nil && f.Spec.FederationData.RelationType == string(opv1beta1.FederationRelationHost) &&
				f.Status.FederationContextId == fcid
		}, time.Minute)
	hostKey := client.ObjectKeyFromObject(found)
	t.Logf("Federation %s: GUEST %s, HOST %s.", fcid, guestKey, hostKey)

	// Lock the federation, then delete everything from the guest.
	expireHostFederation(t, ctx, partneropClient, hostKey)
	waitFederationState(t, ctx, originatingopClient, guestKey, "GUEST federation/"+guestKey.Name, opv1beta1.FederationStateLocked)

	if n := deleteFederationResources(t, ctx, originatingopClient, guestNS, fcid); n == 0 {
		t.Fatalf("no GUEST resource found for federation %s: the walkthrough should have left some", fcid)
	}
	waitFederationResourcesGone(t, ctx, partneropClient, hostKey.Namespace, fcid)

	deleteAndWait(t, ctx, originatingopClient, &opv1beta1.Federation{ObjectMeta: metav1.ObjectMeta{Name: guestKey.Name, Namespace: guestKey.Namespace}},
		"GUEST federation/"+guestKey.Name)
	waitForDeletion(t, ctx, partneropClient, &opv1beta1.Federation{ObjectMeta: metav1.ObjectMeta{Name: hostKey.Name, Namespace: hostKey.Namespace}},
		"HOST federation/"+hostKey.Name, lifecycleTimeout)
	t.Logf("HOST federation/%s deleted by the partnerop API.", hostKey.Name)
}

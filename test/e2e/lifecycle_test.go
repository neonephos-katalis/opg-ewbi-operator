package e2e

import (
	"context"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	opv1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// runExpiryRenewalStage (K8s): the HOST federation expires and becomes LOCKED, the guest sees it,
// then the guest renews it (renew-federation annotation, copied to the HOST federation).
//
// The deletion of the resources of a LOCKED federation is only checked by the REST walkthrough:
// here the guest reaches partnerop with the kind admin kubeconfig, which the host delete
// protection policy does not exempt (in a real K8s federation the guest uses guest-sa).
func runExpiryRenewalStage(t *testing.T, tc *testContext, partneropClient, originatingopClient client.Client) {
	if tc.hostFederation == (client.ObjectKey{}) {
		t.Fatalf("the HOST Federation from stage 01 is required")
	}
	ctx := context.Background()
	guestKey := client.ObjectKey{Name: tc.federationName, Namespace: tc.originatingopNamespace}

	expireHostFederation(t, ctx, partneropClient, tc.hostFederation)
	waitFederationState(t, ctx, partneropClient, tc.hostFederation, "HOST federation/"+tc.hostFederation.Name, opv1beta1.FederationStateLocked)
	waitFederationState(t, ctx, originatingopClient, guestKey, "GUEST federation/"+guestKey.Name+" (synced from the host)", opv1beta1.FederationStateLocked)

	renewFromGuest(t, ctx, partneropClient, originatingopClient, guestKey, tc.hostFederation)
}

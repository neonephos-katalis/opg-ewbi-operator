package e2e

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	opv1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// restExtraZoneID is a second zone, used only to walk the whole zone lifecycle
// (offer, subscribe, unsubscribe, withdraw) without touching the zone used by the next stages.
const restExtraZoneID = "e2e-rest-extra-zone"

// runRestZoneStage checks the REST zone flow:
//
//  1. the platform operator offers zones by editing status.zoneDetails of the partnerop HOST
//     Federation; the partnerop controller notifies them to the guest (partnerStatusLink,
//     ZONES/ADD) and the originatingop GUEST Federation lists them as AVAILABLE;
//  2. an AvailabilityZone on originatingop subscribes to a zone (POST /{fcid}/zones): it becomes
//     AVAILABLE and the zone is AVAILABLE on the HOST Federation;
//  3. deleting that AvailabilityZone unsubscribes (DELETE /{fcid}/zones/{zoneId}): the HOST zone
//     goes back to offered (empty status);
//  4. withdrawing a zone from the HOST Federation removes it from the GUEST one (ZONES/REMOVE).
func runRestZoneStage(t *testing.T, tc *testContext, rc *restContext, partneropClient, originatingopClient client.Client) {
	if tc.federationContextID == "" || tc.hostFederation == (client.ObjectKey{}) {
		t.Fatalf("federationContextId and the partnerop Federation from stage 01 (Federation) are required")
	}
	ctx := context.Background()

	guestFed := &opv1beta1.Federation{}
	guestFed.Name, guestFed.Namespace = tc.federationName, tc.originatingopNamespace
	hostFed := &opv1beta1.Federation{}
	hostFed.Name, hostFed.Namespace = tc.hostFederation.Name, tc.hostFederation.Namespace

	// 1. Offer two zones on the HOST side.
	updateHostZones(t, ctx, partneropClient, tc.hostFederation, func(z []opv1beta1.ZoneDetails) []opv1beta1.ZoneDetails {
		return append(z,
			opv1beta1.ZoneDetails{ZoneId: tc.zoneID, GeographyDetails: "e2e", Geolocation: "45.07,7.68"},
			opv1beta1.ZoneDetails{ZoneId: restExtraZoneID, GeographyDetails: "e2e"})
	})
	t.Logf("Offered zones %s and %s on partnerop Federation %s.", tc.zoneID, restExtraZoneID, hostFed.Name)

	waitForCondition(t, ctx, originatingopClient, guestFed, "federation/"+guestFed.Name+" (offered zones AVAILABLE)", func() bool {
		return zoneStatus(guestFed.Status.ZoneDetails, tc.zoneID) == "AVAILABLE" &&
			zoneStatus(guestFed.Status.ZoneDetails, restExtraZoneID) == "AVAILABLE"
	}, 2*time.Minute)
	t.Logf("originatingop Federation lists the offered zones: %+v", guestFed.Status.ZoneDetails)

	waitForCondition(t, ctx, partneropClient, hostFed, "partnerop federation/"+hostFed.Name+" (zones notified)", func() bool {
		notified := map[string]string{}
		_ = json.Unmarshal([]byte(hostFed.Annotations[opv1beta1.FederationNotifiedZonesAnnotation]), &notified)
		_, a := notified[tc.zoneID]
		_, b := notified[restExtraZoneID]
		return a && b
	}, 2*time.Minute)

	// 2. Subscribe to both zones. The first one stays subscribed for the next stages.
	mainZone := subscribeRestZone(t, ctx, tc, rc, originatingopClient, tc.zoneID)
	tc.zoneName = mainZone.Name
	extraZone := subscribeRestZone(t, ctx, tc, rc, originatingopClient, restExtraZoneID)

	waitForCondition(t, ctx, partneropClient, hostFed, "partnerop federation/"+hostFed.Name+" (zones subscribed)", func() bool {
		return zoneStatus(hostFed.Status.ZoneDetails, tc.zoneID) == "AVAILABLE" &&
			zoneStatus(hostFed.Status.ZoneDetails, restExtraZoneID) == "AVAILABLE"
	}, 2*time.Minute)
	t.Logf("partnerop Federation marks both zones AVAILABLE (subscribed).")

	// 3. Unsubscribe from the extra zone.
	if err := originatingopClient.Delete(ctx, extraZone); err != nil {
		t.Fatalf("deleting AvailabilityZone %q: %v", extraZone.Name, err)
	}
	waitForDeletion(t, ctx, originatingopClient, extraZone, "availabilityzone/"+extraZone.Name, 2*time.Minute)
	waitForCondition(t, ctx, partneropClient, hostFed, "partnerop federation/"+hostFed.Name+" (extra zone unsubscribed)", func() bool {
		return hasZone(hostFed.Status.ZoneDetails, restExtraZoneID) && zoneStatus(hostFed.Status.ZoneDetails, restExtraZoneID) == ""
	}, 2*time.Minute)
	t.Logf("AvailabilityZone %q deleted, zone %s is offered again on partnerop.", extraZone.Name, restExtraZoneID)

	// 4. Withdraw the extra zone from the HOST side.
	updateHostZones(t, ctx, partneropClient, tc.hostFederation, func(z []opv1beta1.ZoneDetails) []opv1beta1.ZoneDetails {
		out := z[:0]
		for _, d := range z {
			if d.ZoneId != restExtraZoneID {
				out = append(out, d)
			}
		}
		return out
	})
	waitForCondition(t, ctx, originatingopClient, guestFed, "federation/"+guestFed.Name+" (extra zone removed)", func() bool {
		return !hasZone(guestFed.Status.ZoneDetails, restExtraZoneID) &&
			zoneStatus(guestFed.Status.ZoneDetails, tc.zoneID) == "AVAILABLE"
	}, 2*time.Minute)
	t.Logf("Zone %s withdrawn: originatingop Federation zones are now %+v", restExtraZoneID, guestFed.Status.ZoneDetails)
}

// subscribeRestZone creates a GUEST AvailabilityZone for zoneId and waits for it to be AVAILABLE.
func subscribeRestZone(t *testing.T, ctx context.Context, tc *testContext, rc *restContext, c client.Client, zoneId string) *opv1beta1.AvailabilityZone {
	t.Helper()

	zone := loadRestSample[opv1beta1.AvailabilityZone](t, "zone.yaml")
	zone.Namespace = tc.originatingopNamespace
	zone.Name = "zone-" + zoneId
	zone.Spec.RelationType = string(opv1beta1.FederationRelationGuest)
	zone.Spec.FederationContextId = tc.federationContextID
	zone.Spec.ZoneId = zoneId
	zone.Spec.ZoneNotifLink = rc.originatingopAPIURL

	reused := createOrGet(t, ctx, c, zone)
	t.Logf("AvailabilityZone %q %s (zoneId=%s).", zone.Name, reusedLabel(reused), zoneId)

	waitForCondition(t, ctx, c, zone, "availabilityzone/"+zone.Name, func() bool {
		return zone.Status.State == opv1beta1.ZoneStateAvailable
	}, 2*time.Minute)
	return zone
}

// updateHostZones edits status.zoneDetails of the HOST Federation, as a platform operator would.
func updateHostZones(t *testing.T, ctx context.Context, c client.Client, key client.ObjectKey, edit func([]opv1beta1.ZoneDetails) []opv1beta1.ZoneDetails) {
	t.Helper()
	waitBeforePartneropUpdate(t)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fed := &opv1beta1.Federation{}
		if err := c.Get(ctx, key, fed); err != nil {
			return err
		}
		fed.Status.ZoneDetails = edit(fed.Status.ZoneDetails)
		return c.Status().Update(ctx, fed)
	})
	if err != nil {
		t.Fatalf("updating zoneDetails of partnerop Federation %s: %v", key, err)
	}
}

func waitForDeletion(t *testing.T, ctx context.Context, c client.Client, obj client.Object, label string, timeout time.Duration) {
	t.Helper()
	key := client.ObjectKeyFromObject(obj)
	deadline := time.Now().Add(timeout)
	for {
		err := c.Get(ctx, key, obj)
		if apierrors.IsNotFound(err) {
			return
		}
		if err != nil {
			t.Fatalf("getting %s: %v", label, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s to be deleted (finalizers=%v)", timeout, label, obj.GetFinalizers())
		}
		t.Logf("polling %s deletion...", label)
		time.Sleep(pollInterval)
	}
}

func hasZone(zones []opv1beta1.ZoneDetails, id string) bool {
	for _, z := range zones {
		if z.ZoneId == id {
			return true
		}
	}
	return false
}

func zoneStatus(zones []opv1beta1.ZoneDetails, id string) string {
	for _, z := range zones {
		if z.ZoneId == id {
			return z.Status
		}
	}
	return ""
}

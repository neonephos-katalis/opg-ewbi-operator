/*
Copyright 2025.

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

package rest

import (
	"context"
	"fmt"

	opgmodels "github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ZoneReconciler reconciles a Zone object
type ZoneReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	opg.OPGClientsMapInterface
}

// AcceptZone subscribes the guest to a zone offered by the host (GSMA ZoneSubscribe,
// POST /{federationContextId}/zones). On success the AvailabilityZone becomes AVAILABLE.
func (r *ZoneReconciler) AcceptZone(ctx context.Context, zone *v1beta1.AvailabilityZone, fed *v1beta1.Federation) error {
	log := ctrl.Log
	if fed.Spec.FederationData.RestOptions == nil {
		return fmt.Errorf("federation %s has no restOptions", fed.Name)
	}
	body := opgmodels.ZoneSubscribeJSONRequestBody{
		AcceptedAvailabilityZones: []opgmodels.ZoneIdentifier{zone.Spec.ZoneId},
	}
	if zone.Spec.ZoneNotifLink != "" {
		link := zone.Spec.ZoneNotifLink
		body.AvailZoneNotifLink = &link
	}
	res, err := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	).ZoneSubscribeWithResponse(ctx, fed.Status.FederationContextId, body)
	if err != nil {
		log.Error(err, ">>> [AZ][REST] Error subscribing zone", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		zone.Status.State = "" // still a new zone: the subscription is retried at the next reconcile
		return err
	}
	switch code := res.StatusCode(); {
	case code >= 200 && code < 300:
		log.Info(">>> [AZ][REST] Zone subscribed on the host", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		zone.Status.State = v1beta1.ZoneStateAvailable
		return nil
	case code == 409:
		log.Info(">>> [AZ][REST] 409 - zone already subscribed on the host", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		zone.Status.State = v1beta1.ZoneStateAvailable
		return nil
	case code == 400 || code == 404 || code == 422:
		// the host refuses this zone (e.g. not offered): retrying would not change the answer
		log.Info(">>> [AZ][REST] Zone subscription refused by the host", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId, "status", code, "body", string(res.Body))
		zone.Status.State = v1beta1.ZoneStateFailed
		return nil
	default:
		// 5xx or unexpected answer: keep the zone new (empty state) and return a transient error,
		// so the controller retries the subscription instead of marking the zone FAILED.
		zone.Status.State = ""
		return apierrors.NewServiceUnavailable(fmt.Sprintf("host zone subscribe returned HTTP %d: %s", code, string(res.Body)))
	}
}

// DeleteZone unsubscribes the guest from a zone (GSMA ZoneUnsubscribe,
// DELETE /{federationContextId}/zones/{zoneId}). A zone already absent on the host is fine.
func (r *ZoneReconciler) DeleteZone(ctx context.Context, zone *v1beta1.AvailabilityZone, fed *v1beta1.Federation) error {
	log := ctrl.Log
	if fed.Spec.FederationData.RestOptions == nil {
		return nil
	}
	res, err := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	).ZoneUnsubscribeWithResponse(ctx, fed.Status.FederationContextId, zone.Spec.ZoneId)
	if err != nil {
		log.Error(err, ">>> [AZ][REST] Error unsubscribing zone", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		return err
	}
	switch code := res.StatusCode(); {
	case code >= 200 && code < 300:
		log.Info(">>> [AZ][REST] Zone unsubscribed on the host", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		return nil
	case code == 404:
		log.Info(">>> [AZ][REST] Zone already absent on the host, deleting it anyway", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		return nil
	case code == 501:
		// older hosts do not implement ZoneUnsubscribe: do not block the deletion forever
		log.Info(">>> [AZ][REST] Host does not implement zone unsubscribe (501), deleting the zone locally", "name", zone.Name, "namespace", zone.Namespace, "zoneId", zone.Spec.ZoneId)
		return nil
	default:
		return fmt.Errorf("host zone unsubscribe returned HTTP %d: %s", code, string(res.Body))
	}
}

// UpdateZoneStatus is the host-side callback for zone resource changes (availZoneNotifLink).
// The zone state is driven by the subscription (AcceptZone) and by the ZONES/STATUS
// partnerStatusLink callbacks on the federation: nothing to send here.
func (r *ZoneReconciler) UpdateZoneStatus(ctx context.Context, zone *v1beta1.AvailabilityZone, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [AZ][REST] Zone resource notifications (availZoneNotifLink) are not sent", "name", zone.Name, "namespace", zone.Namespace)
	return nil
}

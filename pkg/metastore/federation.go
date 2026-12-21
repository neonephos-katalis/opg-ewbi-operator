package metastore

import (
	"context"
	"time"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	v1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/uuid"
	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/zones"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	k8scli "sigs.k8s.io/controller-runtime/pkg/client"
)

type Federation struct {
	*models.FederationRequestData
	ClientCredentials        ClientCredentials
	OfferedAvailabilityZones *[]models.ZoneDetails
}

// func isValidFederationStatus(status string) bool {
// 	switch v1beta1.FederationState(status) {
// 	case v1beta1.FederationStateFailed, v1beta1.FederationStateTemporaryFailure, v1beta1.FederationStateAvailable, v1beta1.FederationStateLocked, v1beta1.FederationStateNotAvailable:
// 		return true
// 	}
// 	return false
// }

func (c *k8sClient) searchFederation(ctx context.Context, federationContextId string, role string) (*v1beta1.Federation, error) {
	var fedList v1beta1.FederationList
	if err := c.kubernetes.List(ctx, &fedList, client.InNamespace(c.getNamespace())); err != nil {
		return nil, err
	}
	if len(fedList.Items) == 0 {
		return nil, errors.Wrapf(ErrNotFound, "Federation not found for federationContextId: %s and role: %s", federationContextId, role)
	}
	for i := range fedList.Items {
		fed := fedList.Items[i]
		if fed.Spec.FederationData.RelationType == role && fed.Status.FederationContextId == federationContextId {
			return &fed, nil
		}
	}
	return nil, errors.Wrapf(ErrNotFound, "Federation not found for federationContextId: %s and role: %s", federationContextId, role)
}

func (c *k8sClient) CreateFederation(ctx context.Context, fed *Federation) (*v1beta1.Federation, error) {
	fedId := uuid.V5(*fed.OrigOPFederationId + *fed.OrigOPCountryCode)
	namespace := c.namespace
	if c.clusterWide {
		namespace = "fedrest-" + uuid.Base36(fedId)[:12]
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
		if err := c.kubernetes.Create(ctx, ns); err != nil && !k8serrors.IsAlreadyExists(err) {
			return nil, errors.Wrapf(err, "unable to create namespace %s", namespace)
		}
	}
	fedHost := &v1beta1.Federation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "fed-" + fedId,
			Namespace: namespace,
		},
		Spec: v1beta1.FederationSpec{
			FederationData: &v1beta1.FederationData{
				RelationType:       string(v1beta1.FederationRelationHost),
				TechnologyType:     string(v1beta1.FederationTechnologyRest),
				OrigOPFederationId: *fed.OrigOPFederationId,
				InitialDate:        metav1.Time{Time: fed.InitialDate},
				OrigOPCountryCode:  string(*fed.OrigOPCountryCode),
				RestOptions: &v1beta1.RestOptions{
					PartnerStatusLink: fed.PartnerStatusLink,
				},
			},
		},
	}
	if fed.OrigOPFixedNetworkCodes != nil {
		fedHost.Spec.FixedNetworkIds = *fed.OrigOPFixedNetworkCodes
	}
	if fed.OrigOPMobileNetworkCodes != nil {
		fedHost.Spec.MobileNetworkIds = &v1beta1.MobileNetworkIds{}

		if fed.OrigOPMobileNetworkCodes.Mcc != nil {
			fedHost.Spec.MobileNetworkIds.Mcc = *fed.OrigOPMobileNetworkCodes.Mcc
		}
		if fed.OrigOPMobileNetworkCodes.Mncs != nil {
			fedHost.Spec.MobileNetworkIds.Mncs = *fed.OrigOPMobileNetworkCodes.Mncs
		}
	}
	if err := c.createK8sObject(fedHost); err != nil {
		return nil, err
	}
	return fedHost, nil
}

func (c *k8sClient) GetFederation(ctx context.Context, federationContextID string) (*Federation, error) {
	fed, err := c.searchFederation(ctx, federationContextID, "HOST")
	if err != nil {
		return nil, err
	}
	offeredZones := make([]models.ZoneDetails, len(fed.Status.ZoneDetails))
	for i, z := range fed.Status.ZoneDetails {
		offeredZones[i] = models.ZoneDetails{
			ZoneId:           z.ZoneId,
			Geolocation:      &(z.Geolocation),
			GeographyDetails: z.GeographyDetails,
		}
	}

	// restOptions is optional in the CRD: a HOST federation without it must not panic.
	var partnerStatusLink string
	if fed.Spec.FederationData.RestOptions != nil {
		partnerStatusLink = fed.Spec.FederationData.RestOptions.PartnerStatusLink
	}

	// The guest's mobile network codes are optional: a HOST federation without them must not panic.
	var mobileNetworkCodes *models.MobileNetworkIds
	if fed.Spec.MobileNetworkIds != nil {
		mobileNetworkCodes = &models.MobileNetworkIds{
			Mcc:  &fed.Spec.MobileNetworkIds.Mcc,
			Mncs: &fed.Spec.MobileNetworkIds.Mncs,
		}
	}

	return &Federation{
		FederationRequestData: &models.FederationRequestData{
			InitialDate:              fed.Spec.FederationData.InitialDate.Time,
			OrigOPCountryCode:        &fed.Spec.FederationData.OrigOPCountryCode,
			OrigOPFixedNetworkCodes:  &fed.Spec.FixedNetworkIds,
			OrigOPMobileNetworkCodes: mobileNetworkCodes,
			PartnerStatusLink:        partnerStatusLink,
		},
		OfferedAvailabilityZones: &offeredZones,
	}, nil
}

func (c *k8sClient) GetK8SFederation(ctx context.Context, federationContextID string) (*v1beta1.Federation, error) {
	fed, err := c.searchFederation(ctx, federationContextID, "HOST")
	if err != nil {
		return nil, err
	}
	return fed, nil
}
func (c *k8sClient) UpdateFederationStatus(ctx context.Context, federationCallbackID string, updates *models.PartnerStatusLinkJSONRequestBody) error {
	fed, err := c.searchFederation(ctx, federationCallbackID, "GUEST")
	if err != nil {
		return err
	}
	originalFed := fed.DeepCopy()
	fed.Status.ZoneDetails = applyZoneUpdates(fed.Status.ZoneDetails, updates)

	removeFromSlice := func(slice []string, toRemove []string) []string {
		removeMap := make(map[string]bool)
		for _, val := range toRemove {
			removeMap[val] = true
		}
		var result []string
		for _, val := range slice {
			if !removeMap[val] {
				result = append(result, val)
			}
		}
		return result
	}
	if updates.RemoveMobileNetworkIds != nil && fed.Status.MobileNetworkIds != nil {
		if updates.RemoveMobileNetworkIds.Mcc != nil {
			if fed.Status.MobileNetworkIds.Mcc == *updates.RemoveMobileNetworkIds.Mcc {
				fed.Status.MobileNetworkIds.Mcc = ""
			}
		}
		if updates.RemoveMobileNetworkIds.Mncs != nil {
			fed.Status.MobileNetworkIds.Mncs = removeFromSlice(fed.Status.MobileNetworkIds.Mncs, *updates.RemoveMobileNetworkIds.Mncs)
		}
	}

	if updates.AddMobileNetworkIds != nil {
		// ADD keeps the codes already known (it used to reset them, losing the previous ones)
		if fed.Status.MobileNetworkIds == nil {
			fed.Status.MobileNetworkIds = &v1beta1.MobileNetworkIds{}
		}
		if updates.AddMobileNetworkIds.Mcc != nil {
			fed.Status.MobileNetworkIds.Mcc = *updates.AddMobileNetworkIds.Mcc
		}
		if updates.AddMobileNetworkIds.Mncs != nil {
			fed.Status.MobileNetworkIds.Mncs = append(fed.Status.MobileNetworkIds.Mncs, *updates.AddMobileNetworkIds.Mncs...)
		}
	}
	if updates.EdgeDiscoverySvcEndPoint != nil {
		fed.Status.EdgeDiscoveryServiceEndPoint = mapServiceEndpointToK8s(updates.EdgeDiscoverySvcEndPoint)
	}
	if updates.LcmSvcEndPoint != nil {
		fed.Status.LcmServiceEndPoint = mapServiceEndpointToK8s(updates.LcmSvcEndPoint)
	}
	// State notified by the host (e.g. LOCKED when the federation expires)
	if updates.FederationStatus != nil && *updates.FederationStatus != "" {
		fed.Status.State = v1beta1.FederationState(*updates.FederationStatus)
	}
	fed.Status.UpdateDetails = &v1beta1.UpdateDetails{
		UpdateDate:    metav1.Time{Time: updates.ModificationDate},
		ObjectType:    string(updates.ObjectType),
		OperationType: string(updates.OperationType),
	}
	return c.patchK8sStatus(originalFed, fed)

}

// applyZoneUpdates applies the zone part of a GSMA partnerStatusLink callback to the zones of
// a GUEST federation: ZONES/REMOVE (removeZones), ZONES/ADD (addZones, AVAILABLE unless the
// zone is already known) and ZONES/STATUS (zoneStatus). The fields are applied whatever the
// operationType, in this order, so that a non-standard callback carrying more of them (e.g.
// ADD + zoneStatus) still gives the expected result.
func applyZoneUpdates(current []v1beta1.ZoneDetails, updates *models.PartnerStatusLinkJSONRequestBody) []v1beta1.ZoneDetails {
	res := current
	if updates.RemoveZones != nil {
		toRemove := make(map[string]bool, len(*updates.RemoveZones))
		for _, id := range *updates.RemoveZones {
			toRemove[id] = true
		}
		kept := make([]v1beta1.ZoneDetails, 0, len(res))
		for _, z := range res {
			if !toRemove[z.ZoneId] {
				kept = append(kept, z)
			}
		}
		res = kept
	}
	if updates.AddZones != nil {
		existing := make(map[string]bool, len(res))
		for _, z := range res {
			existing[z.ZoneId] = true
		}
		var added []models.ZoneDetails
		for _, z := range *updates.AddZones {
			if !existing[z.ZoneId] { // already offered: do not duplicate it
				existing[z.ZoneId] = true
				added = append(added, z)
			}
		}
		res = append(res, zones.FromAPI(added, nil)...)
	}
	if updates.ZoneStatus != nil {
		status := make(map[string]string, len(*updates.ZoneStatus))
		for _, zs := range *updates.ZoneStatus {
			status[zs.ZoneId] = string(zs.Status)
		}
		for i := range res {
			if s, ok := status[res[i].ZoneId]; ok {
				res[i].Status = s
			}
		}
	}
	return res
}

func (c *k8sClient) RemoveFederation(ctx context.Context, federationContextID string) error {
	fed, err := c.searchFederation(ctx, federationContextID, "HOST")
	if err != nil {
		return err
	}
	if err := c.kubernetes.Delete(context.TODO(), fed, &k8scli.DeleteOptions{}); err != nil {
		return errors.Wrapf(err, "unable to remove federation")
	}
	return nil
}

// RenewFederation (HOST side) restarts the validity window of the federation from now and
// brings it back to AVAILABLE, also when it is LOCKED.
func (c *k8sClient) RenewFederation(ctx context.Context, federationContextID string) (*v1beta1.Federation, error) {
	fed, err := c.searchFederation(ctx, federationContextID, "HOST")
	if err != nil {
		return nil, err
	}
	originalFed := fed.DeepCopy()
	fed.SetValidity(time.Now())
	fed.Status.State = v1beta1.FederationStateAvailable
	if err := c.patchK8sStatus(originalFed, fed); err != nil {
		return nil, err
	}
	return fed, nil
}

func (c *k8sClient) AddAvailabilityZones(ctx context.Context, federationContextId string, azs []string) error {
	fed, err := c.searchFederation(ctx, federationContextId, "HOST")
	if err != nil {
		return err
	}
	originalFed := fed.DeepCopy()
	accepted := make(map[string]bool, len(azs))
	for _, az := range azs {
		accepted[az] = true
	}
	// by index: ranging by value modified a copy, so the status was never saved
	for i := range fed.Status.ZoneDetails {
		if accepted[fed.Status.ZoneDetails[i].ZoneId] {
			fed.Status.ZoneDetails[i].Status = string(v1beta1.ZoneStateAvailable)
		}
	}
	return c.patchK8sStatus(originalFed, fed)
}

// RemoveAvailabilityZone (HOST side, GSMA ZoneUnsubscribe) releases a zone the guest had
// subscribed to: the zone stays offered, its status goes back to empty ("offered").
func (c *k8sClient) RemoveAvailabilityZone(ctx context.Context, federationContextID, id string) error {
	fed, err := c.searchFederation(ctx, federationContextID, "HOST")
	if err != nil {
		return err
	}
	originalFed := fed.DeepCopy()
	for i := range fed.Status.ZoneDetails {
		if fed.Status.ZoneDetails[i].ZoneId == id {
			fed.Status.ZoneDetails[i].Status = ""
			return c.patchK8sStatus(originalFed, fed)
		}
	}
	return errors.Wrapf(ErrNotFound, "zone %s not offered in federation %s", id, federationContextID)
}

func (c *k8sClient) PartnerDetailsCallback(ctx context.Context, federationCallbackId models.FederationContextId, request *models.PartnerDetailsCallbackJSONRequestBody) (*v1beta1.Federation, error) {
	// The partnerDetailsCallbackLink is called by the host on the guest: the federation to
	// update is the GUEST one (searching HOST always returned "not found").
	fed, err := c.searchFederation(ctx, federationCallbackId, "GUEST")
	if err != nil {
		return nil, err
	}
	origFed := fed.DeepCopy()
	if request.EdgeDiscoveryServiceEndPoint != nil {
		fed.Status.EdgeDiscoveryServiceEndPoint = mapServiceEndpointToK8s(request.EdgeDiscoveryServiceEndPoint)
	}
	if request.LcmServiceEndPoint != nil {
		fed.Status.LcmServiceEndPoint = mapServiceEndpointToK8s(request.LcmServiceEndPoint)
	}
	if request.OfferedAvailabilityZones != nil {
		fed.Status.ZoneDetails = zones.FromAPI(*request.OfferedAvailabilityZones, fed.Status.ZoneDetails)
	}
	if request.PartnerOPCountryCode != nil {
		fed.Status.PartnerOPCountryCode = *request.PartnerOPCountryCode
	}
	if request.PartnerOPFederationId != nil {
		fed.Status.PartnerOPFederationId = *request.PartnerOPFederationId
	}
	if request.PartnerOPFixedNetworkCodes != nil {
		fed.Status.FixedNetworkIds = *request.PartnerOPFixedNetworkCodes
	}
	if request.PartnerOPMobileNetworkCodes != nil {
		fed.Status.MobileNetworkIds = &v1beta1.MobileNetworkIds{
			Mcc: defaultIfNil(request.PartnerOPMobileNetworkCodes.Mcc),
		}
		if request.PartnerOPMobileNetworkCodes.Mncs != nil {
			fed.Status.MobileNetworkIds.Mncs = *request.PartnerOPMobileNetworkCodes.Mncs
		}
	}
	fed.Status.FederationExpiryDate = metav1.NewTime(request.FederationExpiryDate)
	fed.Status.FederationRenewalDate = metav1.NewTime(request.FederationRenewalDate)
	fed.Status.PlatformCaps = request.PlatformCaps

	if err := c.patchK8sStatus(origFed, fed); err != nil {
		return nil, err
	}
	return fed, nil
}

func mapServiceEndpointToK8s(apiEndpoint *models.ServiceEndpoint) *v1beta1.ServiceEndpoint {
	if apiEndpoint == nil {
		return nil // Se l'API non ci dà nulla, restituiamo nil
	}
	k8sEndpoint := &v1beta1.ServiceEndpoint{
		Port: apiEndpoint.Port,
	}

	if apiEndpoint.Fqdn != nil {
		k8sEndpoint.Fqdn = *apiEndpoint.Fqdn
	}
	// append: indexing the nil slices of k8sEndpoint used to panic on the first address
	if apiEndpoint.Ipv4Addresses != nil {
		k8sEndpoint.Ipv4Addresses = append(k8sEndpoint.Ipv4Addresses, *apiEndpoint.Ipv4Addresses...)
	}
	if apiEndpoint.Ipv6Addresses != nil {
		for _, ip := range *apiEndpoint.Ipv6Addresses {
			if s, ok := ip.(string); ok {
				k8sEndpoint.Ipv6Addresses = append(k8sEndpoint.Ipv6Addresses, s)
			}
		}
	}

	return k8sEndpoint
}

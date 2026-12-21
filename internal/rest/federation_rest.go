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
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	opgmodels "github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/zones"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// FederationReconciler reconciles a Federation object
type FederationReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	opg.OPGClientsMapInterface
}

func handleFederationProblemDetails(log logr.Logger, code int, p *opgmodels.ProblemDetails) {
	log.Info(">>> [Federation] Response with error", "error", code, "details", p)
}

func (r *FederationReconciler) CreateFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation] Using OPG API to create federation", "name", fed.Name, "namespace", fed.Namespace)
	var partnerStatusLink string
	var tokenUrl string
	if fed.Spec.FederationData.RestOptions != nil {
		partnerStatusLink = fed.Spec.FederationData.RestOptions.PartnerStatusLink
		tokenUrl = fed.Spec.FederationData.RestOptions.TokenUrl
	}
	// Prepare the request payload for creating a federation
	origOPFedID := models.FederationIdentifier(fed.Spec.FederationData.OrigOPFederationId)
	fedReq := opgmodels.FederationRequestData{
		InitialDate:        fed.Spec.FederationData.InitialDate.Time,
		OrigOPCountryCode:  &fed.Spec.FederationData.OrigOPCountryCode,
		OrigOPFederationId: &origOPFedID,
		PartnerStatusLink:  partnerStatusLink,
	}
	if len(fed.Spec.FixedNetworkIds) > 0 {
		fedReq.OrigOPFixedNetworkCodes = &fed.Spec.FixedNetworkIds
	}
	if fed.Spec.MobileNetworkIds != nil {
		if fed.Spec.MobileNetworkIds.Mcc != "" || len(fed.Spec.MobileNetworkIds.Mncs) != 0 {
			fedReq.OrigOPMobileNetworkCodes = &opgmodels.MobileNetworkIds{
				Mcc:  &fed.Spec.MobileNetworkIds.Mcc,
				Mncs: &fed.Spec.MobileNetworkIds.Mncs,
			}
		}
	}
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		tokenUrl,
		fed.Spec.FederationData.ClientId,
	)

	// Call the OPG API to create the federation
	res, err := opgClient.CreateFederationWithResponse(context.TODO(), fedReq)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error Creating resource status", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()

	switch {
	case statusCode == 200:
		federResponse := res.JSON200
		log.Info(">>> [Federation][REST] 200 (Create) - Federation meta-info request accepted.", "name", fed.Name, "namespace", fed.Namespace)
		// Zones offered by the host: they become the zones of the federation (AVAILABLE).
		// Zones added later by the host arrive with the ZONES/ADD partnerStatusLink callback.
		var offered []models.ZoneDetails
		if federResponse.OfferedAvailabilityZones != nil {
			offered = *federResponse.OfferedAvailabilityZones
		}
		zoneDetails := zones.FromAPI(offered, fed.Status.ZoneDetails)

		// Early return: se non ci sono cambiamenti sostanziali, usciamo prima di copiare tutti i campi
		if CompareSameAZs(fed.Status.ZoneDetails, zoneDetails) && fed.Status.State == v1beta1.FederationStateAvailable {
			return nil
		}

		fed.Status.ZoneDetails = zoneDetails

		if federResponse.FederationExpiryDate != nil {
			fed.Status.FederationExpiryDate = metav1.Time{Time: *federResponse.FederationExpiryDate}
		}
		if federResponse.FederationRenewalDate != nil {
			fed.Status.FederationRenewalDate = metav1.Time{Time: *federResponse.FederationRenewalDate}
		}
		if federResponse.FederationContextId != nil {
			fed.Status.FederationContextId = *federResponse.FederationContextId
		}
		// the inline conversion indexed nil slices and panicked as soon as the host sent an IP
		if federResponse.EdgeDiscoveryServiceEndPoint != nil {
			fed.Status.EdgeDiscoveryServiceEndPoint = mapServiceEndpointToK8s(federResponse.EdgeDiscoveryServiceEndPoint)
		}
		if federResponse.LcmServiceEndPoint != nil {
			fed.Status.LcmServiceEndPoint = mapServiceEndpointToK8s(federResponse.LcmServiceEndPoint)
		}

		if federResponse.PartnerOPFederationId != nil {
			fed.Status.PartnerOPFederationId = *federResponse.PartnerOPFederationId
		}
		if federResponse.PartnerOPCountryCode != nil {
			fed.Status.PartnerOPCountryCode = *federResponse.PartnerOPCountryCode
		}
		if federResponse.PartnerOPFixedNetworkCodes != nil {
			fed.Status.FixedNetworkIds = *federResponse.PartnerOPFixedNetworkCodes
		}

		if pmnc := federResponse.PartnerOPMobileNetworkCodes; pmnc != nil {
			fed.Status.MobileNetworkIds = &v1beta1.MobileNetworkIds{
				Mcc:  *pmnc.Mcc,
				Mncs: *pmnc.Mncs,
			}
		}
		fed.Status.FederationContextId = string(*federResponse.FederationContextId)
		fed.Status.State = v1beta1.FederationStateAvailable
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 408:
		return fmt.Errorf("Federation %s not established (408 Timeout)", fed.Name)
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "status", statusCode, "body", string(res.Body))
		fed.Status.State = v1beta1.FederationStateNotAvailable
	}
	return nil
}
func (r *FederationReconciler) PatchFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Updating DATA for Federation.", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)

	params := opgmodels.UpdateFederationJSONRequestBody{
		AddFixedNetworkIds:  &fed.Spec.UpdateData.AddFixedNetworkIds,
		AddMobileNetworkIds: &opgmodels.MobileNetworkIds{Mcc: &fed.Spec.UpdateData.AddMobileNetworkIds.Mcc, Mncs: &fed.Spec.UpdateData.AddMobileNetworkIds.Mncs},
		AssocAppPolicies: &opgmodels.AssocApplPolicies{
			PolicyId: fed.Spec.UpdateData.AssocAppPolicies.PolicyId,
			AppIdList: opgmodels.AppIdLocList{
				AppId:     fed.Spec.UpdateData.AssocAppPolicies.AppIdList.AppId,
				AppProvId: fed.Spec.UpdateData.AssocAppPolicies.AppIdList.AppProvId,
				ZoneIds:   &(fed.Spec.UpdateData.AssocAppPolicies.AppIdList.ZoneIds),
			},
		},
		AssocOpsPolicies: &opgmodels.AssocOpsPolicies{
			PolicyId: fed.Spec.UpdateData.AssocOpsPolicies.PolicyId,
			AppIdList: opgmodels.AppIdLocList{
				AppId:     fed.Spec.UpdateData.AssocOpsPolicies.AppIdList.AppId,
				AppProvId: fed.Spec.UpdateData.AssocOpsPolicies.AppIdList.AppProvId,
				ZoneIds:   &(fed.Spec.UpdateData.AssocOpsPolicies.AppIdList.ZoneIds),
			},
		},
		ModificationDate:       fed.Spec.UpdateData.ModificationDate.Time,
		ObjectType:             models.UpdateFederationJSONBodyObjectType(fed.Spec.UpdateData.ObjectType),
		OperationType:          models.UpdateFederationJSONBodyOperationType(fed.Spec.UpdateData.OperationType),
		RemoveFixedNetworkIds:  &fed.Spec.UpdateData.RemoveFixedNetworkIds,
		RemoveMobileNetworkIds: &opgmodels.MobileNetworkIds{Mcc: &fed.Spec.UpdateData.RemoveMobileNetworkIds.Mcc, Mncs: &fed.Spec.UpdateData.RemoveMobileNetworkIds.Mncs},
	}

	// Call the OPG API to get the platform capabilities
	res, err := opgClient.UpdateFederationWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
		params,
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error UPDATING DATA for Federation.", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		updateResponse := res.JSON200
		log.Info(">>> [Federation][REST] 200 (Update) - Federation meta-info request accepted", "name", fed.Name, "namespace", fed.Namespace)
		// all the fields of this response are optional: they used to be dereferenced unchecked
		var offered []models.ZoneDetails
		if updateResponse.OfferedAvailabilityZones != nil {
			offered = *updateResponse.OfferedAvailabilityZones
		}
		zoneDetails := zones.FromAPI(offered, fed.Status.ZoneDetails)
		// Early return: se non ci sono cambiamenti sostanziali, usciamo prima di copiare tutti i campi
		if CompareSameAZs(fed.Status.ZoneDetails, zoneDetails) && fed.Status.State == v1beta1.FederationStateAvailable {
			return nil
		}

		fed.Status.ZoneDetails = zoneDetails
		if updateResponse.AllowedFixedNetworkIds != nil {
			fed.Status.FixedNetworkIds = *updateResponse.AllowedFixedNetworkIds
		}
		if mn := updateResponse.AllowedMobileNetworkIds; mn != nil {
			fed.Status.MobileNetworkIds = &v1beta1.MobileNetworkIds{}
			if mn.Mcc != nil {
				fed.Status.MobileNetworkIds.Mcc = *mn.Mcc
			}
			if mn.Mncs != nil {
				fed.Status.MobileNetworkIds.Mncs = *mn.Mncs
			}
		}
		fed.Status.EdgeDiscoveryServiceEndPoint = mapServiceEndpointToK8s(updateResponse.EdgeDiscoveryServiceEndPoint)
		fed.Status.LcmServiceEndPoint = mapServiceEndpointToK8s(updateResponse.LcmServiceEndPoint)

	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateFailed
	}
	return nil
}
func (r *FederationReconciler) GetHealthFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Getting HEALTH INFO for Federation.", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)

	// Call the OPG API to get the health information for the federation
	res, err := opgClient.GetFederationHealthWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error getting HEALTH INFO for Federation.", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] 200 - Federation health status information object.", "name", fed.Name, "namespace", fed.Namespace)
		healthInfoResponse := res.JSON200.FederationHealthStatus
		fed.Status.FederationHealthInfo.DateAndTimeZoneObject = metav1.Time{Time: healthInfoResponse.FederationStartTime}
		fed.Status.FederationHealthInfo.AlarmState = string(healthInfoResponse.FederationStatus.AlarmState)
		fed.Status.FederationHealthInfo.NumOfAcceptedZones = string(healthInfoResponse.NumOfAcceptedZones)
		fed.Status.FederationHealthInfo.NumOfActiveAlarms = *healthInfoResponse.NumOfActiveAlarms
		fed.Status.FederationHealthInfo.NumOfApplications = *healthInfoResponse.NumOfApplications
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	}
	fed.Annotations[v1beta1.GetHealthInfoAnnotation] = "not-required"
	return nil
}
func (r *FederationReconciler) GetPlatformCapsFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Getting PLATFORM CAPS for Federation.", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)

	params := &opgmodels.GetPlatformCapabilitiesParams{}
	if fed.Spec.CapType != "" {
		capTypeValue := opgmodels.CapabilityID(fed.Spec.CapType)
		params.CapType = &(capTypeValue)
	}

	// Call the OPG API to get the platform capabilities
	res, err := opgClient.GetPlatformCapabilitiesWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
		params,
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error getting PLATFORM CAPS for Federation.", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] Retrieved PLATFORM CAPS capabilities successfully", "name", fed.Name, "namespace", fed.Namespace)
		platformCapResonose := res.JSON200
		if platformCapResonose != nil {
			fed.Status.DeviceConnStatusChangeCap = &v1beta1.Caps{
				CapabilityId:      string(platformCapResonose.DeviceConnStatusChangeCap.CapabilityId),
				MaxiDetectionTime: platformCapResonose.DeviceConnStatusChangeCap.MaxiDetectionTime,
			}
			fed.Status.LocationRetrievalCap = &v1beta1.Caps{
				CapabilityId:     string(platformCapResonose.LocationRetrievalCap.CapabilityId),
				LocationType:     string(platformCapResonose.LocationRetrievalCap.LocationType),
				LocationAccuracy: string(*platformCapResonose.LocationRetrievalCap.LocationAccuracy),
			}
			fed.Status.UserPlaneMgmtEvtCap = &v1beta1.Caps{
				CapabilityId:        string(platformCapResonose.UserPlaneMgmtEvtCap.CapabilityId),
				MaxUserPlaneLatency: platformCapResonose.UserPlaneMgmtEvtCap.MaxUserPlaneLatency,
			}
			fed.Status.DynamicQoSCap = &v1beta1.Caps{
				CapabilityId: string(platformCapResonose.DynamicQoSCap.CapabilityId),
				SupportedQoS: platformCapResonose.DynamicQoSCap.SupportedQoS,
			}
		}
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	}
	fed.Annotations[v1beta1.GetPlatformCapsAnnotation] = "not-required"
	return nil
}
func (r *FederationReconciler) GetServiceAPIFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Getting SERVICE APIs details.", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)
	// Call the OPG API to get the platform capabilities
	res, err := opgClient.GetServiceAPIsDetailsWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
		"api_federation",
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error getting SERVICE APIs details.", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] 200 - List of SERVICE APIs names and associated configuration info as supported capabilities.", "name", fed.Name, "namespace", fed.Namespace)
		serviceResponse := res.JSON200
		fed.Status.Service = &v1beta1.Service{
			ServiceCaps:    serviceResponse.ServiceCaps,
			ServiceType:    string(*serviceResponse.ServiceType),
			ApiRoutingInfo: serviceResponse.ApiRoutingInfo,
		}
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateTemporaryFailure
	}
	fed.Annotations[v1beta1.GetServiceAPIsAnnotation] = "not-required"
	return nil
}
func (r *FederationReconciler) RenewalFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Getting RENEW FEDERATION.", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)
	// Call the OPG API to get the platform capabilities
	res, err := opgClient.RenewFederationWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error getting RENEWAL FEDERATION.", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] 200 - Federation renewal request accepted.", "name", fed.Name, "namespace", fed.Namespace)
		renewalResponse := res.JSON200
		fed.Status.FederationExpiryDate = metav1.Time{Time: renewalResponse.FederationExpiryDate}
		fed.Status.FederationRenewalDate = metav1.Time{Time: renewalResponse.FederationRenewalDate}
		fed.Status.State = v1beta1.FederationStateAvailable
		if renewalResponse.FederationContextId != nil {
			fed.Status.FederationContextId = *renewalResponse.FederationContextId
		}
	case statusCode == 501:
		// The partner does not implement RenewFederation: keep the federation as it is and do
		// not try again (the renewal date is cleared), it will expire at its expiry date.
		log.Info(">>> [Federation][REST] 501 - Partner does not support RenewFederation, federation not renewed.", "name", fed.Name, "namespace", fed.Namespace, "expiryDate", fed.Status.FederationExpiryDate)
		fed.Status.FederationRenewalDate = metav1.Time{}
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateFailed
	}
	fed.Annotations[v1beta1.FederationRenewalAnnotation] = "not-required"
	return nil
}
func (r *FederationReconciler) DeleteFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Deleting external federation", "name", fed.Name, "namespace", fed.Namespace)
	// Get the OPG client for the federation
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)
	// Call the OPG API to delete the federation
	res, err := opgClient.DeleteFederationDetailsWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
	)
	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error deleting external federation", "name", fed.Name, "namespace", fed.Namespace)
		return err
	}

	// Handle the response based on the status code
	statusCode := res.StatusCode()

	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] 200 - Federation removed successfully.", "name", fed.Name, "namespace", fed.Namespace)
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateFailed
	}
	return nil
}

// Update (Callback)
// UpdateFederationStatus (HOST side) notifies the guest of the federation state (e.g. LOCKED)
// through its partnerStatusLink.
func (r *FederationReconciler) UpdateFederationStatus(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	if fed.Spec.FederationData.RestOptions == nil || fed.Spec.FederationData.RestOptions.PartnerStatusLink == "" {
		log.Info(">>> [Federation][REST] No partnerStatusLink configured in Federation, skipping callback", "name", fed.Name, "namespace", fed.Namespace)
		return nil
	}
	status := opgmodels.Status(fed.Status.State)
	if err := r.sendPartnerStatus(ctx, fed, opgmodels.PartnerStatusLinkJSONRequestBody{
		FederationStatus: &status,
		ObjectType:       opgmodels.PartnerStatusLinkJSONBodyObjectTypeFEDERATION,
		OperationType:    opgmodels.PartnerStatusLinkJSONBodyOperationTypeSTATUS,
	}); err != nil {
		return err
	}
	log.Info(">>> [Federation][REST] Federation status callback sent to the guest", "name", fed.Name, "namespace", fed.Namespace, "state", fed.Status.State)
	return nil
}

// NotifyZones (HOST side) tells the guest about the changes of the offered zones, with the
// GSMA partnerStatusLink callback: one request per allowed objectType/operationType pair,
// ZONES/ADD (addZones), ZONES/REMOVE (removeZones) and ZONES/STATUS (zoneStatus).
// It stops at the first refused request, so that the caller retries the whole notification.
func (r *FederationReconciler) NotifyZones(ctx context.Context, fed *v1beta1.Federation, changes zones.Changes) error {
	log := ctrl.Log
	if fed.Spec.FederationData.RestOptions == nil || fed.Spec.FederationData.RestOptions.PartnerStatusLink == "" {
		log.Info(">>> [Federation][REST] No partnerStatusLink configured in Federation, zones not notified", "name", fed.Name, "namespace", fed.Namespace)
		return nil
	}
	if len(changes.Add) > 0 {
		if err := r.sendPartnerStatus(ctx, fed, opgmodels.PartnerStatusLinkJSONRequestBody{
			ObjectType:    opgmodels.PartnerStatusLinkJSONBodyObjectTypeZONES,
			OperationType: opgmodels.PartnerStatusLinkJSONBodyOperationTypeADD,
			AddZones:      zones.ToAPI(changes.Add),
		}); err != nil {
			return err
		}
	}
	if len(changes.Remove) > 0 {
		remove := append([]opgmodels.ZoneIdentifier(nil), changes.Remove...)
		if err := r.sendPartnerStatus(ctx, fed, opgmodels.PartnerStatusLinkJSONRequestBody{
			ObjectType:    opgmodels.PartnerStatusLinkJSONBodyObjectTypeZONES,
			OperationType: opgmodels.PartnerStatusLinkJSONBodyOperationTypeREMOVE,
			RemoveZones:   &remove,
		}); err != nil {
			return err
		}
	}
	if len(changes.Status) > 0 {
		zoneStatus := make([]struct {
			Status opgmodels.Status         `json:"status"`
			ZoneId opgmodels.ZoneIdentifier `json:"zoneId"`
		}, 0, len(changes.Status))
		for _, s := range changes.Status {
			zoneStatus = append(zoneStatus, struct {
				Status opgmodels.Status         `json:"status"`
				ZoneId opgmodels.ZoneIdentifier `json:"zoneId"`
			}{Status: opgmodels.Status(s.Status), ZoneId: s.ZoneId})
		}
		if err := r.sendPartnerStatus(ctx, fed, opgmodels.PartnerStatusLinkJSONRequestBody{
			ObjectType:    opgmodels.PartnerStatusLinkJSONBodyObjectTypeZONES,
			OperationType: opgmodels.PartnerStatusLinkJSONBodyOperationTypeSTATUS,
			ZoneStatus:    &zoneStatus,
		}); err != nil {
			return err
		}
	}
	log.Info(">>> [Federation][REST] Zone changes notified to the guest", "name", fed.Name, "namespace", fed.Namespace,
		"added", len(changes.Add), "removed", len(changes.Remove), "status", len(changes.Status))
	return nil
}

// sendPartnerStatus POSTs a GSMA partnerStatusLink callback to the guest. federationContextId
// and modificationDate are required by the GSMA spec and set here. Katalis releases before this
// one reject federationContextId as read-only (400): in that case the request is sent again
// without it, so that a guest that is not updated yet still gets the notification.
func (r *FederationReconciler) sendPartnerStatus(ctx context.Context, fed *v1beta1.Federation, body opgmodels.PartnerStatusLinkJSONRequestBody) error {
	log := ctrl.Log
	fcid := fed.Status.FederationContextId
	body.FederationContextId = &fcid
	body.ModificationDate = time.Now().UTC()
	opgClient := r.GetOPGClient(fcid, fed.Spec.FederationData.RestOptions.PartnerStatusLink, "host")

	res, err := opgClient.PartnerStatusLinkWithResponse(ctx, fcid, body)
	if err != nil {
		return err
	}
	if res.StatusCode() == 400 && strings.Contains(strings.ToLower(string(res.Body)), "readonly") {
		log.Info(">>> [Federation][REST] Guest rejects federationContextId in the callback (older Katalis), retrying without it", "name", fed.Name, "namespace", fed.Namespace)
		body.FederationContextId = nil
		if res, err = opgClient.PartnerStatusLinkWithResponse(ctx, fcid, body); err != nil {
			return err
		}
	}
	if code := res.StatusCode(); code < 200 || code >= 300 {
		return fmt.Errorf("partnerStatusLink callback %s/%s refused by the guest: HTTP %d %s", body.ObjectType, body.OperationType, code, string(res.Body))
	}
	return nil
}

func (r *FederationReconciler) DetailsFederation(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log
	log.Info(">>> [Federation][REST] Calling DetailsFederation", "name", fed.Name, "namespace", fed.Namespace)

	callbackBody := opgmodels.PartnerDetailsJSONRequestBody{
		FederationContextId: &fed.Status.FederationContextId,
	}
	log.Info(">>> [Federation][REST] PartnerDetails body", "body", callbackBody)

	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.TokenUrl,
		fed.Spec.FederationData.ClientId,
	)

	res, err := opgClient.PartnerDetailsWithResponse(
		context.TODO(),
		fed.Spec.FederationData.ClientId,
		callbackBody,
	)

	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error sending App callback")
		return err
	}
	statusCode := res.StatusCode()
	switch {
	case statusCode == 200:
		log.Info(">>> [Federation][REST] 200 - Expected response to a successful call back signup", "status", statusCode)
		// optional fields: the pointers inside the endpoints used to be dereferenced unchecked
		if res.JSON200.EdgeDiscoveryServiceEndPoint != nil {
			fed.Status.EdgeDiscoveryServiceEndPoint = mapServiceEndpointToK8s(res.JSON200.EdgeDiscoveryServiceEndPoint)
		}
		if res.JSON200.LcmServiceEndPoint != nil {
			fed.Status.LcmServiceEndPoint = mapServiceEndpointToK8s(res.JSON200.LcmServiceEndPoint)
		}
		if res.JSON200.OfferedAvailabilityZones != nil {
			fed.Status.ZoneDetails = zones.FromAPI(*res.JSON200.OfferedAvailabilityZones, fed.Status.ZoneDetails)
		}
		if res.JSON200.PartnerOPCountryCode != nil {
			fed.Status.PartnerOPCountryCode = *res.JSON200.PartnerOPCountryCode
		}
		if res.JSON200.PartnerOPFederationId != nil {
			fed.Status.PartnerOPFederationId = *res.JSON200.PartnerOPFederationId
		}
		if res.JSON200.PartnerOPFixedNetworkCodes != nil {
			fed.Status.FixedNetworkIds = *res.JSON200.PartnerOPFixedNetworkCodes
		}
		if mn := res.JSON200.PartnerOPMobileNetworkCodes; mn != nil {
			fed.Status.MobileNetworkIds = &v1beta1.MobileNetworkIds{}
			if mn.Mcc != nil {
				fed.Status.MobileNetworkIds.Mcc = *mn.Mcc
			}
			if mn.Mncs != nil {
				fed.Status.MobileNetworkIds.Mncs = *mn.Mncs
			}
		}
		fed.Status.FederationExpiryDate = metav1.NewTime(res.JSON200.FederationExpiryDate)
		fed.Status.FederationRenewalDate = metav1.NewTime(res.JSON200.FederationRenewalDate)
		fed.Status.PlatformCaps = res.JSON200.PlatformCaps
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateFailed
	}
	return nil
}

func (r *FederationReconciler) UpdateFederationDetailsStatus(ctx context.Context, fed *v1beta1.Federation) error {
	log := ctrl.Log

	// Check if callback is configured
	if fed.Spec.FederationData.RestOptions == nil || fed.Spec.FederationData.RestOptions.PartnerStatusLink == "" {
		log.Info(">>> [AppDep][REST] No callback StatusLink configured in Federation, skipping callback")
		return nil
	}
	if fed.Status.PlatformCaps == nil {
		return fmt.Errorf("Missing platform caps for federation %s", fed.Name)
	}

	var partnerMobileNetCodes *models.MobileNetworkIds
	if fed.Status.MobileNetworkIds != nil {
		partnerMobileNetCodes = &models.MobileNetworkIds{
			Mcc:  &fed.Status.MobileNetworkIds.Mcc,
			Mncs: &fed.Status.MobileNetworkIds.Mncs,
		}
	}
	var edgeDiscoveryServiceEndPoint *models.ServiceEndpoint
	if fed.Status.EdgeDiscoveryServiceEndPoint != nil {
		edgeDiscoveryServiceEndPoint = &models.ServiceEndpoint{
			Fqdn:          &fed.Status.EdgeDiscoveryServiceEndPoint.Fqdn,
			Ipv4Addresses: &fed.Status.EdgeDiscoveryServiceEndPoint.Ipv4Addresses,
			// Ipv6Addresses: &k8sFed.Status.EdgeDiscoveryServiceEndPoint.Ipv6Addresses,
			Port: fed.Status.EdgeDiscoveryServiceEndPoint.Port,
		}
	}
	var lcmServiceEndPoint *models.ServiceEndpoint
	if fed.Status.LcmServiceEndPoint != nil {
		lcmServiceEndPoint = &models.ServiceEndpoint{
			Fqdn:          &fed.Status.LcmServiceEndPoint.Fqdn,
			Ipv4Addresses: &fed.Status.LcmServiceEndPoint.Ipv4Addresses,
			// Ipv6Addresses: &k8sFed.Status.LcmServiceEndPoint.Ipv6Addresses,
			Port: fed.Status.LcmServiceEndPoint.Port,
		}
	}

	log.Info(">>> [Federation][REST] Sending App callback to Guest", "name", fed.Name, "namespace", fed.Namespace, "callbackURL", fed.Spec.FederationData.RestOptions.PartnerStatusLink)

	callbackBody := opgmodels.PartnerDetailsCallbackJSONRequestBody{
		EdgeDiscoveryServiceEndPoint: edgeDiscoveryServiceEndPoint,
		LcmServiceEndPoint:           lcmServiceEndPoint,
		// built in a shadowed variable before: the callback always carried an empty list
		OfferedAvailabilityZones:    zones.ToAPI(fed.Status.ZoneDetails),
		PartnerOPMobileNetworkCodes: partnerMobileNetCodes,
		FederationExpiryDate:        fed.Status.FederationExpiryDate.Time,
		FederationRenewalDate:       fed.Status.FederationRenewalDate.Time,
		PartnerOPCountryCode:        &fed.Status.PartnerOPCountryCode,
		PartnerOPFederationId:       &fed.Status.PartnerOPFederationId,
		PartnerOPFixedNetworkCodes:  &fed.Status.FixedNetworkIds,
		PlatformCaps:                fed.Status.PlatformCaps,
	}
	log.Info(">>> [Federation][REST] Callback body", "body", callbackBody)
	// Get callback client (pointing to Guest's callback URL via Federation.spec.partner.statusLink)
	opgClient := r.GetOPGClient(
		fed.Status.FederationContextId,
		fed.Spec.FederationData.RestOptions.PartnerStatusLink,
		"host",
	)

	res, err := opgClient.PartnerDetailsCallbackWithResponse(
		context.TODO(),
		fed.Status.FederationContextId,
		callbackBody,
	)

	if err != nil {
		log.Error(err, ">>> [Federation][REST] Error sending App callback")
		return err
	}
	statusCode := res.StatusCode()
	switch {
	case statusCode == 204:
		log.Info(">>> [Federation][REST] 204 (Callback) - Expected response to a successful call back processing", "status", statusCode)
	case statusCode == 400:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON400)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 401:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON401)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 404:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON404)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 409:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON409)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 422:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON422)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 500:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON500)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 503:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON503)
		fed.Status.State = v1beta1.FederationStateFailed
	case statusCode == 520:
		handleFederationProblemDetails(log, statusCode, res.ApplicationproblemJSON520)
		fed.Status.State = v1beta1.FederationStateFailed
	default:
		log.Info(">>> [Federation][REST] Unexpected Status Code", "name", fed.Name, "namespace", fed.Namespace, "status", statusCode)
		fed.Status.State = v1beta1.FederationStateFailed
	}
	return nil
}

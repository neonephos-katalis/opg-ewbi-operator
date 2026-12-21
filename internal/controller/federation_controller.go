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

package controller

import (
	"context"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/k8s"
	policy "github.com/neonephos-katalis/opg-ewbi-operator/internal/k8s/policy"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/rest"

	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/uuid"
	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/zones"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// FederationReconciler reconciles a Federation object
type FederationReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	opg.OPGClientsMapInterface
	K8sClient  *k8s.FederationReconciler
	K8sPolicy  *policy.FederationReconciler
	RestClient *rest.FederationReconciler
}

type ExternalFederationClient interface {
	CreateFederation(ctx context.Context, f *v1beta1.Federation) error
	DeleteFederation(ctx context.Context, f *v1beta1.Federation) error
	UpdateFederationStatus(ctx context.Context, f *v1beta1.Federation) error        //CALLBACK when REST (HOST Side), FUNCTION FOR THE WATCHER for K8s (GUEST Side)
	DetailsFederation(ctx context.Context, f *v1beta1.Federation) error             //POST /{federationContextId}/partner
	UpdateFederationDetailsStatus(ctx context.Context, f *v1beta1.Federation) error //Callback /{federationContextId}/partner
	PatchFederation(ctx context.Context, f *v1beta1.Federation) error
	GetHealthFederation(ctx context.Context, f *v1beta1.Federation) error
	GetPlatformCapsFederation(ctx context.Context, f *v1beta1.Federation) error
	GetServiceAPIFederation(ctx context.Context, f *v1beta1.Federation) error
	RenewalFederation(ctx context.Context, f *v1beta1.Federation) error
}

func (r *FederationReconciler) getExternalClient(isRest bool) ExternalFederationClient {
	if isRest {
		return r.RestClient
	}
	return r.K8sClient
}

// SetupWithManager sets up the controller with the Manager.
func (r *FederationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1beta1.Federation{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: func(e event.UpdateEvent) bool {
				oldFed := e.ObjectOld.(*v1beta1.Federation)
				newFed := e.ObjectNew.(*v1beta1.Federation)
				if len(oldFed.GetFinalizers()) != len(newFed.GetFinalizers()) {
					return true
				}
				if newFed.Generation != oldFed.Generation {
					return true
				}
				if newFed.Annotations[v1beta1.FederationPolicyAnnotation] == "not-set" ||
					newFed.Annotations[v1beta1.FederationRenewalAnnotation] == "required" ||
					newFed.Annotations[v1beta1.GetHealthInfoAnnotation] == "required" ||
					newFed.Annotations[v1beta1.GetPlatformCapsAnnotation] == "required" ||
					newFed.Annotations[v1beta1.GetUpdateDetailsAnnotation] == "required" ||
					newFed.Annotations[v1beta1.UpdateDataAnnotation] == "required" {
					return true
				}
				isGuest := newFed.Spec.FederationData.RelationType == "GUEST"
				if !isGuest && oldFed.Status.State != newFed.Status.State {
					return true
				}
				if !isGuest && !reflect.DeepEqual(oldFed.Status.UpdateDetails, newFed.Status.UpdateDetails) {
					return true
				}
				// HOST: the offered zones are edited in the status; their changes are notified to the guest
				if !isGuest && !reflect.DeepEqual(oldFed.Status.ZoneDetails, newFed.Status.ZoneDetails) {
					return true
				}
				return false
			},
		})).
		Named("federation").
		// Add watch on the channel receiving events from remote clusters, to trigger reconciliation when an event is received
		WatchesRawSource(
			source.Channel(
				k8s.FederationRemoteEvents,
				&handler.EnqueueRequestForObject{},
			),
		).
		Complete(r)
}

// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=federations,verbs=*
// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=federations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=federations/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=create

func (r *FederationReconciler) Reconcile(
	ctx context.Context,
	req ctrl.Request,
) (res ctrl.Result, err error) {
	log := ctrl.Log
	log.Info(">>> [Federation] Starting RECONCILE FUNCTION", "name", req.Name, "namespace", req.Namespace)
	defer log.Info(">>> [Federation] End RECONCILE FUNCTION", "name", req.Name, "namespace", req.Namespace)

	// Getting main federation or requeue
	var fed v1beta1.Federation
	if err := r.Get(ctx, req.NamespacedName, &fed); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, ">>> [Federation] Error getting resource", "name", req.Name, "namespace", req.Namespace)
		return ctrl.Result{}, err
	}

	isGuest := IsGuestResource(fed.Spec.FederationData.RelationType)
	isRest := IsRestTechnology(fed.Spec.FederationData.TechnologyType)
	extClient := r.getExternalClient(isRest) // Get the appropriate external client based on the federation technology

	if fed.Annotations == nil {
		fed.Annotations = make(map[string]string)
	}
	if fed.Labels == nil {
		fed.Labels = make(map[string]string)
	}
	annotations := fed.Annotations
	//Helper function to set the status to NotAvailable and update the resource
	originalFed := fed.DeepCopy()
	defer func() {
		isDeleting := !fed.GetDeletionTimestamp().IsZero()
		if err != nil && !isDeleting {
			if isTransientError(err) {
				log.Info(">>> [Federation] Transient error detected in Reconcile, will retry without changing state", "name", fed.Name, "namespace", fed.Namespace, "error", err.Error())
			} else {
				log.Error(err, ">>> [Federation] UNEXPECTED ERROR detected in Reconcile, setting state to Failed before patching", "name", fed.Name, "namespace", fed.Namespace)
				fed.Status.State = v1beta1.FederationStateFailed
			}
		}

		// Metadata Patch (Annotations, Labels, Finalizers)
		metaChanged := !reflect.DeepEqual(fed.Annotations, originalFed.Annotations) ||
			!reflect.DeepEqual(fed.Labels, originalFed.Labels) ||
			!reflect.DeepEqual(fed.Finalizers, originalFed.Finalizers)

		if metaChanged {
			currentStatus := fed.Status.DeepCopy()
			// Using Patch instead of Update to avoid overwriting changes made by other controllers
			if patchErr := r.Patch(ctx, &fed, client.MergeFrom(originalFed)); patchErr != nil {
				if !apierrors.IsNotFound(patchErr) {
					log.Error(patchErr, ">>> [Federation] UNEXPECTED ERROR during Federation Metadata UPDATE.", "name", fed.Name, "namespace", fed.Namespace)
				}
				if err == nil {
					err = patchErr
				}
				return // If there's an error patching metadata, we return early to avoid patching status with potentially inconsistent data
			}
			if currentStatus != nil {
				fed.Status = *currentStatus
			}
			// Alignment of the resource version after patching metadata
			originalFed.SetResourceVersion(fed.GetResourceVersion())
		}

		if isDeleting {
			return
		}

		// Status Update
		if patchErr := r.Status().Patch(ctx, &fed, client.MergeFrom(originalFed)); patchErr != nil {
			if !apierrors.IsNotFound(patchErr) {
				log.Error(patchErr, ">>> [Federation] UNEXPECTED ERROR during Federation Status UPDATE.", "name", fed.Name, "namespace", fed.Namespace)
			}
			if err == nil {
				err = patchErr
			}
		} else {
			log.Info(">>> [Federation] SUCCESSFULLY Reconciled.", "name", fed.Name, "namespace", fed.Namespace)
		}
	}()

	policy := func(action string) error {
		role, policyName := v1beta1.FederationRelationHost, v1beta1.PolicyHostName
		if isGuest {
			role, policyName = v1beta1.FederationRelationGuest, v1beta1.PolicyGuestName
		}
		log.Info(">>> [Federation][POLICY] Updating FederationContextId policy.", "name", fed.Name, "namespace", fed.Namespace, "role", role, "policyName", policyName)
		policyHandler := &policy.FederationReconciler{Client: r.Client, Scheme: r.Scheme}
		if err := policyHandler.FederationContextIdPolicy(ctx, role, policyName, action, fed.Status.FederationContextId); err != nil {
			log.Error(err, ">>> [Federation][POLICY] Error updating FederationContextId policy.", "name", fed.Name, "namespace", fed.Namespace, "role", role, "policyName", policyName)
			return err
		}
		return nil
	}

	// Handle deletion of the federation resource
	if !fed.GetDeletionTimestamp().IsZero() {
		if isGuest {
			hasDependents, depErr := r.resourcesDependOnFederation(ctx, fed.Namespace, fed.Status.FederationContextId)
			if depErr != nil {
				log.Error(depErr, ">>> [Federation] Error checking for dependent resources before deletion.", "name", fed.Name, "namespace", fed.Namespace)
				return ctrl.Result{}, depErr
			}
			if hasDependents {
				log.Info(">>> [Federation] BLOCKED deletion: dependent resources still reference this federationContextId.", "name", fed.Name, "namespace", fed.Namespace, "federationContextId", fed.Status.FederationContextId)
				return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
			}
			if err := extClient.DeleteFederation(ctx, &fed); err != nil {
				log.Error(err, ">>> [Federation] Error during the deletion.", "name", fed.Name, "namespace", fed.Namespace)
				return ctrl.Result{}, err
			}
		}
		if err := policy("remove"); err != nil {
			log.Error(err, ">>> [Federation] Error updating FederationContextId policy during deletion.", "name", fed.Name, "namespace", fed.Namespace)
			return ctrl.Result{}, err
		}
		if controllerutil.RemoveFinalizer(&fed, v1beta1.FederationFinalizer) {
			log.Info(">>> [Federation] Removed basic finalizer for Federation, exiting...", "name", fed.Name, "namespace", fed.Namespace)

		}
		// skipStatusPatch = true
		return ctrl.Result{}, nil
	}

	// Handle creation/finalizer
	if controllerutil.AddFinalizer(&fed, v1beta1.FederationFinalizer) {
		log.Info(">>> [Federation] Added finalizer to Federation", "name", fed.Name, "namespace", fed.Namespace)
		fed.Annotations[v1beta1.FederationPolicyAnnotation] = "not-set"
		if isGuest && !isRest {
			fed.Annotations[v1beta1.FederationWatcherAnnotation] = "not-stopped"
		}
		return ctrl.Result{}, nil
	}

	// Policy management for federation context ID
	if fed.Status.FederationContextId != "" && fed.Annotations[v1beta1.FederationPolicyAnnotation] == "not-set" {
		if err := policy("add"); err != nil {
			log.Error(err, ">>> [Federation] Error updating FederationContextId policy.", "name", fed.Name, "namespace", fed.Namespace)
			return ctrl.Result{}, err
		}
		fed.Annotations[v1beta1.FederationPolicyAnnotation] = "set"
		return ctrl.Result{}, nil
	}

	isNewFed := fed.Status.State == "" && (!isGuest || (fed.Status.FederationContextId == "" && fed.Labels[v1beta1.ResourceIdLabel] == ""))
	watchers := []client.ObjectList{
		&v1beta1.ImageList{},
		&v1beta1.AvailabilityZoneList{},
		&v1beta1.ArtefactList{},
		&v1beta1.ApplicationDeploymentList{},
		&v1beta1.ApplicationOnboardingList{},
		&v1beta1.ConsumptionMonitoringList{},
	}
	if !isGuest {
		// Host federation handling
		if isNewFed {
			fed.Status.FederationContextId = uuid.CreateFederationContextId(fed.Spec.FederationData.OrigOPFederationId, fed.Spec.FederationData.InitialDate, fed.Spec.FederationData.OrigOPCountryCode)
			fed.Labels[v1beta1.ResourceIdLabel] = "fed-" + uuid.V5(fed.Spec.FederationData.OrigOPFederationId+fed.Spec.FederationData.OrigOPCountryCode)
			// New federation: AVAILABLE, with its validity window starting from the creation of the CR.
			// The window is not computed from spec.initialDate: that date is chosen by the guest and,
			// if it is in the past, the federation would be born already expired.
			if fed.Status.FederationExpiryDate.IsZero() {
				fed.SetValidity(federationStart(&fed))
			}
			fed.Status.State = v1beta1.FederationStateAvailable
		} else {
			// A renewal request (K8s: annotation set by the guest) is handled before the expiry
			// check, so that a LOCKED federation can be brought back to AVAILABLE.
			if annotations[v1beta1.FederationRenewalAnnotation] == "required" {
				fed.SetValidity(time.Now())
				fed.Status.State = v1beta1.FederationStateAvailable
				fed.Annotations[v1beta1.FederationRenewalAnnotation] = "not-required"
				log.Info(">>> [Federation] Federation renewed", "name", fed.Name, "namespace", fed.Namespace, "newExpiryDate", fed.Status.FederationExpiryDate)
			}
			result, stop := r.federationExpiry(&fed)
			// If isRest is true, the host sends a CALLBACK to the GUEST when the federation state
			// changes (e.g. AVAILABLE -> LOCKED), so that the guest does not keep using it.
			if isRest && fed.Status.State != originalFed.Status.State {
				log.Info(">>> [Federation][REST] Execution CALLBACK OPERATION via OPG EWBI API", "name", fed.Name, "namespace", fed.Namespace, "state", fed.Status.State)
				if err := extClient.UpdateFederationStatus(ctx, &fed); err != nil {
					// do not fail the reconcile (it would set the state to FAILED): the state is saved anyway
					log.Error(err, ">>> [Federation][REST] Error during CALLBACK OPERATION via OPG EWBI API.", "name", fed.Name, "namespace", fed.Namespace)
				}
			}
			if stop {
				return result, nil
			}
			if isRest && !r.notifyZones(ctx, &fed, extClient) {
				// the guest did not accept the notification: retry later, without failing the federation
				if result.RequeueAfter == 0 || result.RequeueAfter > zoneNotifyRetry {
					result.RequeueAfter = zoneNotifyRetry
				}
			}
			if err := r.hostFederationActions(ctx, &fed, isRest, extClient, annotations); err != nil {
				return ctrl.Result{}, err
			}
			return result, nil
		}
	} else {
		// Guest federation handling
		// New Federation: Create it on the host
		if isNewFed {
			fed.Status.State = v1beta1.FederationStateNotAvailable
			fed.Labels[v1beta1.ResourceIdLabel] = "fed-" + uuid.V5(fed.Spec.FederationData.OrigOPFederationId+fed.Spec.FederationData.OrigOPCountryCode)
			if err := extClient.CreateFederation(ctx, &fed); err != nil {
				log.Error(err, ">>> [Federation] Error APPLYING/UPDATING SPEC Federation", "name", fed.Name, "namespace", fed.Namespace)
				return ctrl.Result{}, err
			}
		} else {
			switch fed.Status.State {
			case v1beta1.FederationStateLocked:
				log.Info(">>> [Federation] Federation is LOCKED", "name", fed.Name, "namespace", fed.Namespace)
				if fed.Annotations[v1beta1.FederationWatcherAnnotation] == "not-stopped" {
					if !isRest {
						if err := k8s.StopAllRemoteWatchers(ctx, r.Client, &fed, fed.Namespace, fed.Status.FederationContextId, watchers...); err != nil {
							log.Error(err, ">>> [Federation][K8s] Error STOPPING remote watchers.", "name", fed.Name, "namespace", fed.Namespace)
							return ctrl.Result{}, err
						}
					}
					fed.Annotations[v1beta1.FederationWatcherAnnotation] = "stopped"
				}
				// A LOCKED federation can only be renewed: go on to guestFederationActions when a
				// renewal is requested, otherwise the request would never be sent to the host.
				if fed.Annotations[v1beta1.FederationRenewalAnnotation] != "required" {
					return ctrl.Result{}, nil
				}
			case v1beta1.FederationStateAvailable:
				log.Info(">>> [Federation] Federation is AVAILABLE.", "name", fed.Name, "namespace", fed.Namespace)
				if isRest {
					log.Info(">>> [Federation][REST] Received UPDATEs via CALLBACK OPERATION with OPG EWBI API.", "name", fed.Name, "namespace", fed.Namespace)
				} else {
					if err := k8s.RestartAllRemoteWatcher(ctx, r.Client, &fed, r.Scheme, fed.Namespace, fed.Status.FederationContextId, watchers...); err != nil {
						log.Error(err, ">>> [Federation][K8s] Error RESTARTING remote watchers.", "name", fed.Name, "namespace", fed.Namespace)
						return ctrl.Result{}, err
					}
					if fed.Annotations[v1beta1.FederationWatcherAnnotation] == "not-stopped" {
						fed.Annotations[v1beta1.FederationWatcherAnnotation] = "stopped"
						return ctrl.Result{}, nil
					}
					log.Info(">>> [Federation][K8s] Syncing status...", "name", fed.Name, "namespace", fed.Namespace)
					if err := r.K8sClient.UpdateFederationStatus(ctx, &fed); err != nil {
						return ctrl.Result{}, err
					}
				}
			default:
				if isRest {
					log.Info(">>> [Federation][REST] Received UPDATEs via CALLBACK OPERATION with OPG EWBI API.", "name", fed.Name, "namespace", fed.Namespace)
				} else {
					log.Info(">>> [Federation][K8s] Syncing status...", "name", fed.Name, "namespace", fed.Namespace)
					if err := r.K8sClient.UpdateFederationStatus(ctx, &fed); err != nil {
						log.Error(err, ">>> [Federation][K8s] Error syncing status.", "name", fed.Name, "namespace", fed.Namespace)
						return ctrl.Result{}, err
					}
				}
				log.Info(">>> [Federation] Current state", "name", fed.Name, "namespace", fed.Namespace, "state", fed.Status.State)
			}
			renewalRequested := annotations[v1beta1.FederationRenewalAnnotation] == "required" // read before guestFederationActions resets it
			if err := r.guestFederationActions(ctx, &fed, isRest, extClient, annotations); err != nil {
				return ctrl.Result{}, err
			}
			// K8s: after a renewal request the guest is NOT_AVAILABLE until it reads the new state
			// of the host federation (default case above). The remote watchers may be stopped
			// (LOCKED federation), so come back to read it.
			if !isRest && renewalRequested {
				return ctrl.Result{RequeueAfter: guestRenewalSyncInterval}, nil
			}
		}
		if isRest {
			return r.guestRenewal(ctx, &fed, extClient)
		}
	}
	return ctrl.Result{}, nil
}

// guestRenewal keeps a REST GUEST federation alive: when the renewal date received from the
// host is reached it sends the GSMA RenewFederation request, otherwise it requeues for that
// date. Without it the host locks the federation as soon as it expires.
func (r *FederationReconciler) guestRenewal(ctx context.Context, fed *v1beta1.Federation, extClient ExternalFederationClient) (ctrl.Result, error) {
	log := ctrl.Log
	if fed.Status.State != v1beta1.FederationStateAvailable || fed.Status.FederationRenewalDate.IsZero() {
		return ctrl.Result{}, nil
	}
	if until := time.Until(fed.Status.FederationRenewalDate.Time); until > 0 {
		return ctrl.Result{RequeueAfter: until + time.Second}, nil
	}
	log.Info(">>> [Federation][REST] Renewal date reached, renewing the federation", "name", fed.Name, "namespace", fed.Namespace, "renewalDate", fed.Status.FederationRenewalDate)
	if err := extClient.RenewalFederation(ctx, fed); err != nil {
		log.Error(err, ">>> [Federation][REST] Error renewing the federation", "name", fed.Name, "namespace", fed.Namespace)
		return ctrl.Result{}, err
	}
	if fed.Status.State == v1beta1.FederationStateAvailable && !fed.Status.FederationRenewalDate.IsZero() {
		if until := time.Until(fed.Status.FederationRenewalDate.Time); until > 0 {
			return ctrl.Result{RequeueAfter: until + time.Second}, nil
		}
	}
	return ctrl.Result{}, nil
}

func (r *FederationReconciler) resourcesDependOnFederation(ctx context.Context, namespace string, federationContextId string) (bool, error) {
	if federationContextId == "" {
		return false, nil
	}

	dependentLists := []client.ObjectList{
		&v1beta1.ImageList{},
		&v1beta1.AvailabilityZoneList{},
		&v1beta1.ArtefactList{},
		&v1beta1.ApplicationDeploymentList{},
		&v1beta1.ApplicationOnboardingList{},
	}

	for _, list := range dependentLists {
		if err := r.List(ctx, list, client.InNamespace(namespace)); err != nil {
			return false, err
		}
		objs, err := meta.ExtractList(list)
		if err != nil {
			return false, err
		}
		for _, obj := range objs {
			var fedContextId string
			switch cr := obj.(type) {
			case *v1beta1.Image:
				fedContextId = cr.Spec.FederationContextId
			case *v1beta1.AvailabilityZone:
				fedContextId = cr.Spec.FederationContextId
			case *v1beta1.Artefact:
				fedContextId = cr.Spec.FederationContextId
			case *v1beta1.ApplicationDeployment:
				fedContextId = cr.Spec.FederationContextId
			case *v1beta1.ApplicationOnboarding:
				fedContextId = cr.Spec.FederationContextId
			default:
				continue
			}
			if fedContextId == federationContextId {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *FederationReconciler) guestFederationActions(ctx context.Context, fed *v1beta1.Federation, isRest bool, extClient ExternalFederationClient, annotations map[string]string) error {
	log := ctrl.Log
	if fed.Status.State == v1beta1.FederationStateAvailable || fed.Status.State == v1beta1.FederationStateLocked {
		if _, exists := annotations[v1beta1.FederationRenewalAnnotation]; exists && annotations[v1beta1.FederationRenewalAnnotation] == "required" {
			log.Info(">>> [Federation][K8s] Renewal Federation", "name", fed.Name, "namespace", fed.Namespace)
			if err := extClient.RenewalFederation(ctx, fed); err != nil {
				log.Error(err, ">>> [Federation][K8s] Error (Renewal Federation).", "name", fed.Name, "namespace", fed.Namespace)
				return err
			}
			// K8s: the new state comes later from the host through the watcher.
			// REST: RenewalFederation has already set the state from the host's answer, keep it.
			if !isRest {
				fed.Status.State = v1beta1.FederationStateNotAvailable
			}
			fed.Annotations[v1beta1.FederationRenewalAnnotation] = "not-required"
		}
	}
	if fed.Status.State == v1beta1.FederationStateAvailable {
		if _, exists := annotations[v1beta1.UpdateDataAnnotation]; exists && fed.Annotations[v1beta1.UpdateDataAnnotation] == "required" {
			if isRest {
				// PATCH OPG EWBI API for UpdateData
				log.Info(">>> [Federation][REST] Applying UpdateDataRevision -> Performing PATCH operation", "name", fed.Name, "namespace", fed.Namespace)
			} else {
				log.Info(">>> [Federation][K8s] Applying UpdateDataRevision -> Performing K8s operation", "name", fed.Name, "namespace", fed.Namespace)
			}
			if err := extClient.PatchFederation(ctx, fed); err != nil {
				log.Error(err, ">>> [Federation] Error (UpdateFederationData)", "name", fed.Name, "namespace", fed.Namespace)
				return err
			}
			fed.Annotations[v1beta1.UpdateDataAnnotation] = "not-required"
		}
		if _, exists := annotations[v1beta1.GetHealthInfoAnnotation]; exists && fed.Annotations[v1beta1.GetHealthInfoAnnotation] == "required" {
			if isRest {
				// GET OPG EWBI API for HealthInfo
				log.Info(">>> [Federation][REST] Applying HealthCheckRevision -> Performing GET operation", "name", fed.Name, "namespace", fed.Namespace)
			} else {
				log.Info(">>> [Federation][K8s] Applying HealthCheckRevision -> Performing K8s operation", "name", fed.Name, "namespace", fed.Namespace)
			}
			if err := extClient.GetHealthFederation(ctx, fed); err != nil {
				log.Error(err, ">>> [Federation] Error (HealthCheckInfo)", "name", fed.Name, "namespace", fed.Namespace)
				return err
			}
			fed.Annotations[v1beta1.GetHealthInfoAnnotation] = "not-required"
		}
		if _, exists := annotations[v1beta1.GetPlatformCapsAnnotation]; exists && fed.Annotations[v1beta1.GetPlatformCapsAnnotation] == "required" {
			if isRest {
				//  GET OPG EWBI API for CapType
				log.Info(">>> [Federation][REST] Applying CapTypeRevision -> Performing GET operation", "name", fed.Name, "namespace", fed.Namespace)
			} else {
				log.Info(">>> [Federation][K8s] Applying CapTypeRevision -> Performing K8s operation", "name", fed.Name, "namespace", fed.Namespace)
			}
			if err := extClient.GetPlatformCapsFederation(ctx, fed); err != nil {
				log.Error(err, ">>> [Federation] Error (CapTypeInfo)", "name", fed.Name, "namespace", fed.Namespace)
				return err
			}
			fed.Annotations[v1beta1.GetPlatformCapsAnnotation] = "not-required"
		}
		if _, exists := annotations[v1beta1.GetUpdateDetailsAnnotation]; exists && fed.Annotations[v1beta1.GetUpdateDetailsAnnotation] == "required" {
			if isRest {
				// GET OPG EWBI API for SupportedServerAPI
				log.Info(">>> [Federation][REST] Applying SupportedServerAPIRevision -> Performing GET operation", "name", fed.Name, "namespace", fed.Namespace)
			} else {
				log.Info(">>> [Federation][K8s] Applying SupportedServerAPIRevision -> Performing K8s operation", "name", fed.Name, "namespace", fed.Namespace)
			}
			if err := extClient.GetServiceAPIFederation(ctx, fed); err != nil {
				log.Error(err, ">>> [Federation] Error (SupportedServerAPIInfo)", "name", fed.Name, "namespace", fed.Namespace)
				return err
			}
			fed.Annotations[v1beta1.GetUpdateDetailsAnnotation] = "not-required"
		}
	}
	return nil
}

func (r *FederationReconciler) hostFederationActions(ctx context.Context, fed *v1beta1.Federation, isRest bool, extClient ExternalFederationClient, annotations map[string]string) error {
	log := ctrl.Log
	if fed.Status.State == v1beta1.FederationStateAvailable || fed.Status.State == v1beta1.FederationStateLocked {
		if _, exists := annotations[v1beta1.FederationRenewalAnnotation]; exists && annotations[v1beta1.FederationRenewalAnnotation] == "required" {
			log.Info(">>> [Federation] Received renewal request for Federation", "name", fed.Name, "namespace", fed.Namespace)
		}
	}
	if fed.Status.State == v1beta1.FederationStateAvailable {
		if _, exists := annotations[v1beta1.UpdateDataAnnotation]; exists && fed.Annotations[v1beta1.UpdateDataAnnotation] == "required" {
			log.Info(">>> [Federation] Received update to UPDATE FEDERATION DATA", "name", fed.Name, "namespace", fed.Namespace)
		}
		if _, exists := annotations[v1beta1.GetHealthInfoAnnotation]; exists && fed.Annotations[v1beta1.GetHealthInfoAnnotation] == "required" {
			log.Info(">>> [Federation] Received request to GET HEALTH INFO", "name", fed.Name, "namespace", fed.Namespace)
		}
		if _, exists := annotations[v1beta1.GetPlatformCapsAnnotation]; exists && fed.Annotations[v1beta1.GetPlatformCapsAnnotation] == "required" {
			log.Info(">>> [Federation] Received request to GET PLATFORM CAPABILITIES", "name", fed.Name, "namespace", fed.Namespace)
		}
		if _, exists := annotations[v1beta1.GetUpdateDetailsAnnotation]; exists && fed.Annotations[v1beta1.GetUpdateDetailsAnnotation] == "required" {
			log.Info(">>> [Federation] Received request to GET SUPPORTED SERVER API", "name", fed.Name, "namespace", fed.Namespace)
		}
	}
	return nil
}

// guestRenewalSyncInterval is how long a K8s guest waits, after a renewal request, before reading
// the new state of the host federation.
const guestRenewalSyncInterval = 5 * time.Second

// zoneNotifyRetry is how long the host waits before notifying again zone changes refused by the guest.
const zoneNotifyRetry = 30 * time.Second

// ZoneNotifier is implemented by the REST client: it sends the zone changes of a HOST
// federation to the guest (GSMA partnerStatusLink, ZONES/ADD, REMOVE and STATUS).
type ZoneNotifier interface {
	NotifyZones(ctx context.Context, fed *v1beta1.Federation, changes zones.Changes) error
}

// notifyZones (HOST, REST) sends to the guest the zones added, removed or whose status changed
// since the last notification, recorded in the FederationNotifiedZonesAnnotation. It returns
// false when the guest did not accept the notification (to be retried).
func (r *FederationReconciler) notifyZones(ctx context.Context, fed *v1beta1.Federation, extClient ExternalFederationClient) bool {
	log := ctrl.Log
	notifier, ok := extClient.(ZoneNotifier)
	if !ok {
		return true
	}
	changes := zones.Diff(zones.Decode(fed.Annotations[v1beta1.FederationNotifiedZonesAnnotation]), fed.Status.ZoneDetails)
	if changes.Empty() {
		return true
	}
	if err := notifier.NotifyZones(ctx, fed, changes); err != nil {
		log.Error(err, ">>> [Federation][REST] Error notifying the zones to the guest, will retry", "name", fed.Name, "namespace", fed.Namespace)
		return false
	}
	fed.Annotations[v1beta1.FederationNotifiedZonesAnnotation] = zones.Take(fed.Status.ZoneDetails).Encode()
	return true
}

// federationStart is the beginning of the validity window of a new HOST federation:
// the creation time of the CR (stable across reconciles), or now if it is not set.
func federationStart(fed *v1beta1.Federation) time.Time {
	if !fed.CreationTimestamp.IsZero() {
		return fed.CreationTimestamp.Time
	}
	return time.Now()
}

// federationExpiry handles the validity window of a HOST federation.
//   - At the renewal date the expiry is extended once by FederationValidity (automatic renewal).
//   - At the expiry date the federation becomes LOCKED (the dates are kept, so that the
//     guest and the operators can still see when it expired).
//   - Otherwise it requeues for the next of the two dates.
//
// It returns stop=true when the federation is LOCKED: no further action must be taken on it.
func (r *FederationReconciler) federationExpiry(fed *v1beta1.Federation) (ctrl.Result, bool) {
	log := ctrl.Log
	now := time.Now()
	expiry := fed.Status.FederationExpiryDate
	renewal := fed.Status.FederationRenewalDate

	// One-time automatic renewal, applied before the expiry check so that it is not lost
	// when the reconcile happens after both dates.
	if !renewal.IsZero() && !now.Before(renewal.Time) {
		expiry = metav1.NewTime(renewal.Add(v1beta1.FederationValidity))
		renewal = metav1.Time{}
		fed.Status.FederationExpiryDate = expiry
		fed.Status.FederationRenewalDate = renewal
		log.Info(">>> [Federation] Automatic renewal, expiry date extended. ONLY ONE TIME", "name", fed.Name, "namespace", fed.Namespace, "newExpiryDate", expiry)
	}

	if fed.Status.State == v1beta1.FederationStateLocked {
		return ctrl.Result{}, true
	}

	if !expiry.IsZero() && !now.Before(expiry.Time) {
		fed.Status.State = v1beta1.FederationStateLocked
		log.Info(">>> [Federation] Federation expired, state set to LOCKED", "name", fed.Name, "namespace", fed.Namespace, "expiryDate", expiry)
		return ctrl.Result{}, true
	}

	// Requeue at the next date (renewal or expiry)
	next := expiry.Time
	if !renewal.IsZero() && (next.IsZero() || renewal.Before(&expiry)) {
		next = renewal.Time
	}
	if next.IsZero() {
		return ctrl.Result{}, false
	}
	requeueAfter := next.Sub(now) + time.Second
	log.Info(">>> [Federation] Check Federation Expiry Data", "requeueAfter", requeueAfter)
	return ctrl.Result{RequeueAfter: requeueAfter}, false
}

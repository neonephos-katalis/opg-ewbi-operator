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

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	k8s "github.com/neonephos-katalis/opg-ewbi-operator/internal/k8s"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	rest "github.com/neonephos-katalis/opg-ewbi-operator/internal/rest"
	"github.com/neonephos-katalis/opg-ewbi-operator/pkg/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

// ImageReconciler reconciles an Image object
type ImageReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	opg.OPGClientsMapInterface
	K8sClient  *k8s.ImageReconciler
	RestClient *rest.ImageReconciler
}
type ExternalImageClient interface {
	CreateImage(ctx context.Context, f *v1beta1.Image, fed *v1beta1.Federation) error
	DeleteImage(ctx context.Context, f *v1beta1.Image, fed *v1beta1.Federation) error
	UpdateImageStatus(ctx context.Context, f *v1beta1.Image, fed *v1beta1.Federation) error //Callback for REST and GET for K8s
}

func (r *ImageReconciler) getExternalClient(isRest bool) ExternalImageClient {
	if isRest {
		return r.RestClient
	}
	return r.K8sClient
}

// SetupWithManager sets up the controller with the Manager.
func (r *ImageReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1beta1.Image{}).
		Named("image").
		WatchesRawSource(
			source.Channel(
				k8s.ImageRemoteEvents,
				&handler.EnqueueRequestForObject{},
			),
		).
		Complete(r)
}

// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=images,verbs=*
// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=images/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=opg.ewbi.katalis.com,resources=images/finalizers,verbs=update

func (r *ImageReconciler) Reconcile(ctx context.Context, req ctrl.Request) (res ctrl.Result, err error) {
	log := ctrl.Log
	log.Info(">>> [Image] Starting RECONCILE FUNCTION.", "name", req.Name, "namespace", req.Namespace)
	defer log.Info(">>> [Image] End RECONCILE FUNCTION.", "name", req.Name, "namespace", req.Namespace)

	// Getting main Image or requeue
	var image v1beta1.Image
	if err := r.Get(ctx, req.NamespacedName, &image); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, ">>> [Image] Error getting object.", "name", req.Name, "namespace", req.Namespace)
		return ctrl.Result{}, err
	}

	//Helper function to set the status to NotAvailable and update the resource
	originalImage := image.DeepCopy()
	defer func() {
		isDeleting := !image.GetDeletionTimestamp().IsZero()
		if err != nil && !isDeleting {
			if isTransientError(err) {
				log.Info(">>> [Image] Transient error detected in Reconcile, will retry without changing state", "name", image.Name, "namespace", image.Namespace, "error", err.Error())
			} else {
				log.Error(err, ">>> [Image] UNEXPECTED ERROR detected in Reconcile, setting state to Failed before patching", "name", image.Name, "namespace", image.Namespace)
				image.Status.State = v1beta1.ImageStateError
			}
		}

		// Metadata Patch (Annotations, Labels, Finalizers)
		metaChanged := !reflect.DeepEqual(image.Annotations, originalImage.Annotations) ||
			!reflect.DeepEqual(image.Labels, originalImage.Labels) ||
			!reflect.DeepEqual(image.Finalizers, originalImage.Finalizers)

		if metaChanged {
			currentStatus := image.Status.DeepCopy()
			// Using Patch instead of Update to avoid overwriting changes made by other controllers
			if patchErr := r.Patch(ctx, &image, client.MergeFrom(originalImage)); patchErr != nil {
				if !apierrors.IsNotFound(patchErr) {
					log.Error(patchErr, ">>> [Image] UNEXPECTED ERROR during Image Metadata UPDATE.", "name", image.Name, "namespace", image.Namespace)
				}
				if err == nil {
					err = patchErr
				}
				return // If there's an error patching metadata, we return early to avoid patching status with potentially inconsistent data
			}
			if currentStatus != nil {
				image.Status = *currentStatus
			}
			// Alignment of the resource version after patching metadata
			originalImage.SetResourceVersion(image.GetResourceVersion())
		}

		if isDeleting {
			return
		}

		// Status Update
		if patchErr := r.Status().Patch(ctx, &image, client.MergeFrom(originalImage)); patchErr != nil {
			if !apierrors.IsNotFound(patchErr) {
				log.Error(patchErr, ">>> [Image] UNEXPECTED ERROR during Image Status UPDATE.", "name", image.Name, "namespace", image.Namespace)
			}
			if err == nil {
				err = patchErr
			}
		} else {
			if image.GetDeletionTimestamp().IsZero() {
				log.Info(">>> [Image] SUCCESSFULLY Reconciled.", "name", image.Name, "namespace", image.Namespace)
			}
		}
	}()

	isGuest := IsGuestResource(image.Spec.RelationType)
	fed, isRest, err := GetFederation(ctx, isGuest, r.Client, image.Spec.FederationContextId, image.Namespace)
	extClient := r.getExternalClient(isRest) // Get the appropriate external client based on the federation technology
	if err != nil {
		log.Error(err, ">>> [Image] Should always have a parent federation.", "name", image.Name, "namespace", image.Namespace)
		return ctrl.Result{}, err
	}

	// Handle deletion of the image resource
	if !image.GetDeletionTimestamp().IsZero() {
		if isGuest {
			hasDependents, depErr := r.resourcesDependOnImage(ctx, image.Namespace, image.Spec.FederationContextId, image.Spec.ImageId)
			if depErr != nil {
				log.Error(depErr, ">>> [Image] Error checking for dependent resources before deletion.", "name", image.Name, "namespace", image.Namespace)
				return ctrl.Result{}, depErr
			}
			if hasDependents {
				log.Info(">>> [Image] BLOCKED deletion: dependent Artefacts still reference this imageId.", "name", image.Name, "namespace", image.Namespace, "imageId", image.Spec.ImageId)
				return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
			}
			if err := extClient.DeleteImage(ctx, &image, fed); err != nil {
				log.Error(err, ">>> [Image] Error deleting Image.", "name", image.Name, "namespace", image.Namespace)
				return ctrl.Result{}, err
			}
		}
		if controllerutil.RemoveFinalizer(&image, v1beta1.ImageFinalizer) {
			log.Info(">>> [Image] Removed basic finalizer for Image, exiting...", "name", image.Name, "namespace", image.Namespace)
		}
		return ctrl.Result{}, nil
	}

	// Check if the federation is locked and stop the watcher if it is (K8s only) or stop the callbacks if it is (REST only).
	// Done after the deletion handling: a LOCKED federation must still allow its resources to be cleaned up,
	// otherwise their finalizer is never removed and they stay in Terminating forever.
	if !CheckFederationState(fed, isRest, "Image", image.Name, image.Namespace) {
		return ctrl.Result{}, nil
	}

	// Handle creation/finalizer
	if controllerutil.AddFinalizer(&image, v1beta1.ImageFinalizer) {
		log.Info(">>> [Image] Added finalizer to Image.", "name", image.Name, "namespace", image.Namespace)
		return ctrl.Result{}, nil
	}

	if image.Labels == nil {
		image.Labels = make(map[string]string)
	}

	isNewImage := image.Status.State == ""
	if !isGuest {
		// Host IMAGE handling
		if isNewImage {
			image.Status.State = v1beta1.ImageStatePending
			image.Labels[v1beta1.ResourceIdLabel] = "image-" + uuid.V5(image.Spec.ImageId+image.Spec.FederationContextId)
		} else {
			// Callback for REST and GET for K8s
			if isRest {
				if err := extClient.UpdateImageStatus(ctx, &image, fed); err != nil {
					log.Error(err, ">>> [Image][REST] Error during CALLBACK OPERATION via OPG EWBI API.", "name", image.Name, "namespace", image.Namespace)
					return ctrl.Result{}, err
				}
			} else {
				log.Info(">>> [Image][K8s] Resource updated (GUEST via watcher update through the resource)", "name", image.Name, "namespace", image.Namespace)
			}

		}
		return ctrl.Result{}, nil
	} else {
		// Guest IMAGE handling
		// The id label is written together with the create sent to the partner. A reconcile that
		// sees the label but still an empty state runs before the status patch of the reconcile
		// that sent it (the label patch triggers it): do not send the create a second time.
		// REST only: there a second create is a second POST, answered 409. In K8s mode the create
		// is an idempotent apply, and the state is copied from the HOST resource, which is empty
		// until the host operator reconciles it: the guest must keep applying until it is set.
		if isRest && isNewImage && image.Labels[v1beta1.ResourceIdLabel] != "" {
			log.Info(">>> [Image] Create already sent to the partner, waiting for its status.", "name", image.Name, "namespace", image.Namespace)
			return ctrl.Result{}, nil
		}
		if isNewImage {
			image.Status.State = v1beta1.ImageStatePending
			image.Labels[v1beta1.ResourceIdLabel] = "image-" + uuid.V5(image.Spec.ImageId+image.Spec.FederationContextId)
			if err := extClient.CreateImage(ctx, &image, fed); err != nil {
				log.Error(err, ">>> [Image] Error APPLYING/UPDATING SPEC Image.", "name", image.Name, "namespace", image.Namespace)
				return ctrl.Result{}, err
			}
			log.Info(">>> [Image] SUCCESSFULLY APPLIED SPEC AND SET INITIAL STATUS.", "name", image.Name, "namespace", image.Namespace)
		} else {
			if isRest {
				log.Info(">>> [Image][REST] Received UPDATEs via CALLBACK OPERATION with OPG EWBI API.", "name", image.Name, "namespace", image.Namespace)
			} else {
				if err := extClient.UpdateImageStatus(ctx, &image, fed); err != nil {
					log.Error(err, ">>> [Image][K8s] Error updating Image.", "name", image.Name, "namespace", image.Namespace)
					return ctrl.Result{}, err
				}
			}
		}
	}
	return ctrl.Result{}, nil
}

func (r *ImageReconciler) resourcesDependOnImage(ctx context.Context, namespace string, federationContextId string, imageId string) (bool, error) {
	var artefactList v1beta1.ArtefactList
	if err := r.List(ctx, &artefactList, client.InNamespace(namespace)); err != nil {
		return false, err
	}
	for _, art := range artefactList.Items {
		if art.Spec.FederationContextId != federationContextId || art.Spec.ArtefactBody == nil {
			continue
		}
		for _, component := range art.Spec.ArtefactBody.ComponentSpec {
			for _, imgId := range component.Images {
				if imgId == imageId {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

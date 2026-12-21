package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/rest"
)

// A LOCKED REST guest federation must send the renewal request to the host when it is asked to
// (renew-federation annotation): the LOCKED branch used to return before reaching it.
func TestGuestLockedFederationRenewal(t *testing.T) {
	const fcid = "11111111-2222-5333-8444-555555555555"
	newExpiry := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

	var renewCalls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/"+fcid+"/renew" {
			http.NotFound(w, r)
			return
		}
		renewCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"federationContextId":   fcid,
			"federationExpiryDate":  newExpiry,
			"federationRenewalDate": newExpiry.Add(-time.Hour),
		})
	}))
	defer host.Close()

	lockedGuest := func(renew string) *v1beta1.Federation {
		fed := &v1beta1.Federation{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "fed-guest",
				Namespace:  testNamespace,
				Finalizers: []string{v1beta1.FederationFinalizer},
				Labels:     map[string]string{v1beta1.ResourceIdLabel: "fed-guest"},
				Annotations: map[string]string{
					v1beta1.FederationPolicyAnnotation:  "set",
					v1beta1.FederationWatcherAnnotation: "stopped",
				},
			},
			Spec: v1beta1.FederationSpec{
				FederationData: &v1beta1.FederationData{
					RelationType:      string(v1beta1.FederationRelationGuest),
					TechnologyType:    string(v1beta1.FederationTechnologyRest),
					OrigOPCountryCode: testFederationCountryCode,
					ClientId:          testFederationClientId,
					InitialDate:       metav1.Now(),
					RestOptions:       &v1beta1.RestOptions{TokenUrl: host.URL},
				},
			},
		}
		if renew != "" {
			fed.Annotations[v1beta1.FederationRenewalAnnotation] = renew
		}
		fed.Status.FederationContextId = fcid
		fed.Status.State = v1beta1.FederationStateLocked
		fed.Status.FederationExpiryDate = metav1.NewTime(time.Now().Add(-time.Minute))
		return fed
	}

	reconcile := func(t *testing.T, fed *v1beta1.Federation) *v1beta1.Federation {
		sch := makeTestReconcilerScheme(v1beta1.AddToScheme)
		cl := makeTestReconcilerClient(sch, []client.Object{fed}, []client.Object{fed}, nil)
		clients := opg.NewOPGClientsMap()
		r := &FederationReconciler{
			Client:                 cl,
			Scheme:                 sch,
			OPGClientsMapInterface: clients,
			RestClient:             &rest.FederationReconciler{Client: cl, Scheme: sch, OPGClientsMapInterface: clients},
		}
		key := types.NamespacedName{Name: fed.Name, Namespace: fed.Namespace}
		_, err := r.Reconcile(context.TODO(), ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		got := &v1beta1.Federation{}
		require.NoError(t, cl.Get(context.TODO(), key, got))
		return got
	}

	t.Run("renewal requested: the host is called and the federation is AVAILABLE again", func(t *testing.T) {
		renewCalls.Store(0)
		got := reconcile(t, lockedGuest("required"))
		assert.Equal(t, int32(1), renewCalls.Load(), "RenewFederation must be called once")
		assert.Equal(t, v1beta1.FederationStateAvailable, got.Status.State)
		assert.Equal(t, "not-required", got.Annotations[v1beta1.FederationRenewalAnnotation])
		assert.True(t, got.Status.FederationExpiryDate.Time.Equal(newExpiry), "expiry date from the host answer, got %s", got.Status.FederationExpiryDate)
	})

	t.Run("no renewal requested: the LOCKED federation is left as it is", func(t *testing.T) {
		renewCalls.Store(0)
		got := reconcile(t, lockedGuest(""))
		assert.Equal(t, int32(0), renewCalls.Load())
		assert.Equal(t, v1beta1.FederationStateLocked, got.Status.State)
	})
}

package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/rest"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

var staleFedKey = types.NamespacedName{Name: testFederationName, Namespace: testNamespace}

// staleCacheEnv, while stale, serves the Federation as cached after the label patch but before the status patch.
type staleCacheEnv struct {
	c        client.Client
	r        *FederationReconciler
	snapshot *v1beta1.Federation
	stale    bool
}

func newStaleCacheEnv(t *testing.T, fed *v1beta1.Federation) *staleCacheEnv {
	sch := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(sch))
	require.NoError(t, v1beta1.AddToScheme(sch))
	e := &staleCacheEnv{}
	e.c = fake.NewClientBuilder().WithScheme(sch).
		WithObjects(fed).WithStatusSubresource(&v1beta1.Federation{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if f, ok := obj.(*v1beta1.Federation); ok && e.stale {
					e.snapshot.DeepCopyInto(f)
					return nil
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if err := c.Patch(ctx, obj, patch, opts...); err != nil {
					return err
				}
				if f, ok := obj.(*v1beta1.Federation); ok && e.snapshot == nil {
					e.snapshot = f.DeepCopy()
				}
				return nil
			},
		}).Build()
	m := opg.NewOPGClientsMap()
	e.r = &FederationReconciler{
		Client: e.c, Scheme: sch, OPGClientsMapInterface: m,
		RestClient: &rest.FederationReconciler{Client: e.c, Scheme: sch, OPGClientsMapInterface: m},
	}
	return e
}

func (e *staleCacheEnv) reconcile(t *testing.T, stale bool) *v1beta1.Federation {
	if stale {
		require.NotNil(t, e.snapshot)
		require.NotEmpty(t, e.snapshot.Labels[v1beta1.ResourceIdLabel])
		require.Empty(t, e.snapshot.Status.State)
	}
	e.stale = stale
	_, err := e.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: staleFedKey})
	e.stale = false
	require.NoError(t, err, "reconcile (stale=%v)", stale)
	var f v1beta1.Federation
	require.NoError(t, e.c.Get(context.Background(), staleFedKey, &f))
	return &f
}

func federationWithRest(relation v1beta1.FederationRelation, tokenURL string) federationOpt {
	return func(f *v1beta1.Federation) {
		f.Annotations = map[string]string{v1beta1.FederationPolicyAnnotation: "not-set"}
		f.Spec.FederationData.RelationType = string(relation)
		f.Spec.FederationData.TechnologyType = string(v1beta1.FederationTechnologyRest)
		f.Spec.FederationData.OrigOPFederationId = "orig-op-1"
		f.Spec.FederationData.RestOptions.TokenUrl = tokenURL
	}
}

// fakePartner answers the first POST /partner with 200 and every later one with 409.
func fakePartner(posts *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/partner" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if atomic.AddInt32(posts, 1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"federationContextId":"ctx-from-partner","federationExpiryDate":"2027-01-01T00:00:00Z","federationRenewalDate":"2026-12-31T00:00:00Z","partnerOPFederationId":"p","partnerOPCountryCode":"IT","offeredAvailabilityZones":[{"zoneId":"z1","geographyDetails":"g"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"detail":"already exists"}`))
	}))
}

func TestGuestFederationStaleReadDoesNotPostTwice(t *testing.T) {
	var posts int32
	srv := fakePartner(&posts)
	defer srv.Close()
	e := newStaleCacheEnv(t, makeTestFederation(testFederationName, federationWithFinalizer(),
		federationWithRest(v1beta1.FederationRelationGuest, srv.URL)))

	e.reconcile(t, false)
	got := e.reconcile(t, true)

	require.EqualValues(t, 1, posts, "CreateFederation sent twice")
	require.Equal(t, v1beta1.FederationStateAvailable, got.Status.State)
}

func TestHostFederationStaleReadStaysAvailable(t *testing.T) {
	e := newStaleCacheEnv(t, makeTestFederation(testFederationName, federationWithFinalizer(),
		federationWithRest(v1beta1.FederationRelationHost, "http://unused")))

	e.reconcile(t, false)
	got := e.reconcile(t, true)

	require.Equal(t, v1beta1.FederationStateAvailable, got.Status.State)
	require.False(t, got.Status.FederationExpiryDate.IsZero())
}

func TestGuestFederation409EndsFailed(t *testing.T) {
	posts := int32(1) // the partner already holds this federation: every POST answers 409
	srv := fakePartner(&posts)
	defer srv.Close()
	e := newStaleCacheEnv(t, makeTestFederation(testFederationName, federationWithFinalizer(),
		federationWithRest(v1beta1.FederationRelationGuest, srv.URL)))

	got := e.reconcile(t, false)

	require.EqualValues(t, 2, posts, "CreateFederation did not reach the partner")
	require.Equal(t, v1beta1.FederationStateFailed, got.Status.State)
}

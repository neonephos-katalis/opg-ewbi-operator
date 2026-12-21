package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/opg"
	"github.com/neonephos-katalis/opg-ewbi-operator/internal/rest"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const guestTestFCID = "ctx-guest-create-once"

var guestImageKey = types.NamespacedName{Name: "image-guest", Namespace: testNamespace}

// fakeHostFiles answers POST /{fcid}/files: the first `ok` requests with 200, the others with 409.
func fakeHostFiles(posts *int32, ok int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/files") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if atomic.AddInt32(posts, 1) <= ok {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"detail":"already exists"}`))
	}))
}

func guestRestFederation(tokenURL string) *v1beta1.Federation {
	f := makeTestFederation(testFederationName, federationWithFinalizer(),
		federationWithRest(v1beta1.FederationRelationGuest, tokenURL),
		federationWithFederationState(v1beta1.FederationStateAvailable))
	f.Status.FederationContextId = guestTestFCID
	return f
}

func guestImage() *v1beta1.Image {
	return &v1beta1.Image{
		ObjectMeta: metav1.ObjectMeta{
			Name: guestImageKey.Name, Namespace: guestImageKey.Namespace,
			Finalizers: []string{v1beta1.ImageFinalizer},
		},
		Spec: v1beta1.ImageSpec{
			RelationType:        string(v1beta1.FederationRelationGuest),
			FederationContextId: guestTestFCID,
			ImageId:             "123e4567-e89b-12d3-a456-426614174002",
			ImageBody: &v1beta1.ImageBody{
				AppProviderId: "katalis_provider", ImageName: "nginx", ImageType: "DOCKER", ImageVersionInfo: "latest",
				ImgInsSetArch: "ISA_X86_64",
			},
		},
	}
}

// guestImageEnv serves, while stale, the Image as it was right after the label patch of the first
// reconcile and before its status patch (what the informer cache can return to the next reconcile).
type guestImageEnv struct {
	c        client.Client
	r        *ImageReconciler
	snapshot *v1beta1.Image
	stale    bool
}

func newGuestImageEnv(t *testing.T, objs ...client.Object) *guestImageEnv {
	sch := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(sch))
	require.NoError(t, v1beta1.AddToScheme(sch))
	e := &guestImageEnv{}
	e.c = fake.NewClientBuilder().WithScheme(sch).WithObjects(objs...).
		WithStatusSubresource(&v1beta1.Image{}, &v1beta1.Federation{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if img, ok := obj.(*v1beta1.Image); ok && e.stale {
					e.snapshot.DeepCopyInto(img)
					return nil
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if err := c.Patch(ctx, obj, patch, opts...); err != nil {
					return err
				}
				if img, ok := obj.(*v1beta1.Image); ok && e.snapshot == nil {
					e.snapshot = img.DeepCopy()
					e.snapshot.Status = v1beta1.ImageStatus{}
				}
				return nil
			},
		}).Build()
	m := opg.NewOPGClientsMap()
	e.r = &ImageReconciler{Client: e.c, Scheme: sch, OPGClientsMapInterface: m,
		RestClient: &rest.ImageReconciler{Client: e.c, Scheme: sch, OPGClientsMapInterface: m}}
	return e
}

func (e *guestImageEnv) reconcile(t *testing.T, stale bool) *v1beta1.Image {
	e.stale = stale
	_, err := e.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: guestImageKey})
	e.stale = false
	require.NoError(t, err, "reconcile (stale=%v)", stale)
	var img v1beta1.Image
	require.NoError(t, e.c.Get(context.Background(), guestImageKey, &img))
	return &img
}

// A reconcile that reads the Image between the label patch and the status patch of the reconcile
// that sent the create must not send it again (the second POST got 409 and the Image went ERROR).
func TestGuestImageStaleReadDoesNotPostTwice(t *testing.T) {
	var posts int32
	srv := fakeHostFiles(&posts, 1)
	defer srv.Close()
	e := newGuestImageEnv(t, guestRestFederation(srv.URL), guestImage())

	got := e.reconcile(t, false)
	require.Equal(t, v1beta1.ImageStatePending, got.Status.State)
	require.NotEmpty(t, e.snapshot.Labels[v1beta1.ResourceIdLabel])

	got = e.reconcile(t, true)

	require.EqualValues(t, 1, posts, "CreateImage sent twice")
	require.Equal(t, v1beta1.ImageStatePending, got.Status.State)
}

// A 409 on create means the host already holds the Image: wait for its callbacks instead of ERROR.
func TestGuestImage409OnCreateStaysPending(t *testing.T) {
	var posts int32
	srv := fakeHostFiles(&posts, 0)
	defer srv.Close()
	e := newGuestImageEnv(t, guestRestFederation(srv.URL), guestImage())

	got := e.reconcile(t, false)

	require.EqualValues(t, 1, posts)
	require.Equal(t, v1beta1.ImageStatePending, got.Status.State)
}

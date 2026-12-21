package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	opv1beta1 "github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// runRestAPIContractStage calls the EWBI APIs of both operators directly and checks the answers
// that the GSMA OPG EWBI spec requires (status codes and fields). It changes nothing.
func runRestAPIContractStage(t *testing.T, tc *testContext, rc *restContext, partneropClient client.Client) {
	if tc.federationContextID == "" || tc.artefactID == "" {
		t.Fatalf("federationContextId (stage 01) and artefactId (stage 04) are required")
	}
	ctx := context.Background()
	host, guest, fcid := rc.partneropAPIURL, rc.originatingopAPIURL, tc.federationContextID
	unknown := genUUID()

	t.Run("GetFederationDetails", func(t *testing.T) {
		body := expectStatus(t, http.MethodGet, host+"/"+fcid+"/partner", nil, http.StatusOK)
		var details struct {
			OfferedAvailabilityZones []opv1beta1.ZoneDetails `json:"offeredAvailabilityZones"`
		}
		if err := json.Unmarshal(body, &details); err != nil {
			t.Fatalf("decoding the federation details: %v (%s)", err, body)
		}
		if tc.zoneID != "" && !hasZone(details.OfferedAvailabilityZones, tc.zoneID) {
			t.Fatalf("offeredAvailabilityZones does not list zone %s: %s", tc.zoneID, body)
		}
	})
	t.Run("UnknownFederationIs404", func(t *testing.T) {
		expectStatus(t, http.MethodGet, host+"/"+unknown+"/partner", nil, http.StatusNotFound)
	})
	t.Run("GetArtefact", func(t *testing.T) {
		body := expectStatus(t, http.MethodGet, host+"/"+fcid+"/artefact/"+tc.artefactID, nil, http.StatusOK)
		var art struct {
			ArtefactId string `json:"artefactId"`
		}
		if err := json.Unmarshal(body, &art); err != nil || art.ArtefactId != tc.artefactID {
			t.Fatalf("expected artefact %s, got %s (err=%v)", tc.artefactID, body, err)
		}
	})
	t.Run("UnknownArtefactIs404", func(t *testing.T) {
		expectStatus(t, http.MethodGet, host+"/"+fcid+"/artefact/"+unknown, nil, http.StatusNotFound)
	})
	t.Run("ArtefactFieldsReachTheHost", func(t *testing.T) {
		list := &opv1beta1.ArtefactList{}
		found := findObject(t, ctx, partneropClient, list, tc.partneropNamespace, "HOST Artefact "+tc.artefactID,
			func(o client.Object) bool {
				a := o.(*opv1beta1.Artefact)
				return a.Spec.FederationContextId == fcid && a.Spec.ArtefactId == tc.artefactID
			}, time.Minute)
		body := found.(*opv1beta1.Artefact).Spec.ArtefactBody
		if body == nil || body.RepoType != "PUBLICREPO" || body.ArtefactRepoLocation == nil ||
			body.ArtefactRepoLocation.RepoURL == "" || body.ArtefactDescription == "" {
			t.Fatalf("repoType, artefactRepoLocation and artefactDescription must reach the HOST Artefact, got %+v", body)
		}
	})
	t.Run("SubscribeToZoneNotOfferedIs404", func(t *testing.T) {
		req := map[string]any{"acceptedAvailabilityZones": []string{"zone-not-offered"}, "availZoneNotifLink": guest}
		expectStatus(t, http.MethodPost, host+"/"+fcid+"/zones", req, http.StatusNotFound)
	})
	t.Run("GetZoneDataWithoutZoneIdIs400", func(t *testing.T) {
		expectStatus(t, http.MethodGet, host+"/"+fcid+"/zones", nil, http.StatusBadRequest)
	})
	t.Run("PartnerStatusLinkAcceptsFederationContextId", func(t *testing.T) {
		if tc.zoneID == "" {
			t.Skip("no zone from stage 02")
		}
		// GSMA: federationContextId is required in this callback (it was rejected as read-only).
		req := map[string]any{
			"federationContextId": fcid,
			"objectType":          "ZONES",
			"operationType":       "STATUS",
			"modificationDate":    time.Now().UTC().Format(time.RFC3339),
			"zoneStatus":          []map[string]string{{"zoneId": tc.zoneID, "status": "AVAILABLE"}},
		}
		expectSuccess(t, http.MethodPost, guest+"/"+fcid+"/partnerStatusLink", req)
	})
	t.Run("PartnerStatusLinkUnknownFederationIs404", func(t *testing.T) {
		req := map[string]any{
			"federationContextId": unknown,
			"objectType":          "FEDERATION",
			"operationType":       "STATUS",
			"modificationDate":    time.Now().UTC().Format(time.RFC3339),
			"federationStatus":    "AVAILABLE",
		}
		expectStatus(t, http.MethodPost, guest+"/"+unknown+"/partnerStatusLink", req, http.StatusNotFound)
	})
}

// runRestExpiryRenewalStage: the HOST federation expires and becomes LOCKED, the guest is told
// (partnerStatusLink, FEDERATION/STATUS), then the guest renews it (POST /{fcid}/renew).
func runRestExpiryRenewalStage(t *testing.T, tc *testContext, partneropClient, originatingopClient client.Client) {
	if tc.hostFederation == (client.ObjectKey{}) {
		t.Fatalf("the HOST Federation from stage 01 is required")
	}
	ctx := context.Background()
	guestKey := client.ObjectKey{Name: tc.federationName, Namespace: tc.originatingopNamespace}

	expireHostFederation(t, ctx, partneropClient, tc.hostFederation)
	waitFederationState(t, ctx, partneropClient, tc.hostFederation, "HOST federation/"+tc.hostFederation.Name, opv1beta1.FederationStateLocked)
	waitFederationState(t, ctx, originatingopClient, guestKey, "GUEST federation/"+guestKey.Name+" (notified by the host)", opv1beta1.FederationStateLocked)

	renewFromGuest(t, ctx, partneropClient, originatingopClient, guestKey, tc.hostFederation)
}

// expectStatus sends a request with the X-Client-ID header and checks the status code.
func expectStatus(t *testing.T, method, url string, body any, want int) []byte {
	t.Helper()
	code, resp := doRequest(t, method, url, body)
	if code != want {
		t.Fatalf("%s %s: expected HTTP %d, got %d: %s", method, url, want, code, resp)
	}
	t.Logf("%s %s -> %d", method, url, code)
	return resp
}

// expectSuccess sends a request and expects a 2xx answer.
func expectSuccess(t *testing.T, method, url string, body any) {
	t.Helper()
	code, resp := doRequest(t, method, url, body)
	if code < 200 || code > 299 {
		t.Fatalf("%s %s: expected HTTP 2xx, got %d: %s", method, url, code, resp)
	}
	t.Logf("%s %s -> %d", method, url, code)
}

func doRequest(t *testing.T, method, url string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encoding the request body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, url, err)
	}
	req.Header.Set("X-Client-ID", "e2e")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	resp, _ := io.ReadAll(res.Body)
	return res.StatusCode, resp
}

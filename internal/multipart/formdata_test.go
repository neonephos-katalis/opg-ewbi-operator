package multipart

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	opgmodels "github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
)

// The optional artefact fields must survive the round trip guest (serialize) -> host (parse):
// without repoType / artefactRepoLocation the host cannot know where to pull the artefact from.
func TestUploadArtefactMultipartRoundTrip(t *testing.T) {
	description := "Simple nginx web server"
	repoType := opgmodels.RepoType("PUBLICREPO")
	repoURL := "oci://registry.example.com/charts/nginx"
	fileName := "nginx-chart.tgz"
	fileFormat := opgmodels.ArtefactFileFormat("TARGZ")
	notif := "https://guest.example.com"

	in := opgmodels.UploadArtefactMultipartBody{
		AppProviderId:          "partner_test",
		ArtefactId:             "a11ce000-d05e-4000-8000-000000000002",
		ArtefactName:           "nginxtest_helm",
		ArtefactVersionInfo:    "1.0.0",
		ArtefactVirtType:       "CONTAINER_TYPE",
		ArtefactDescriptorType: "HELM",
		ArtefactDescription:    &description,
		RepoType:               &repoType,
		ArtefactRepoLocation:   &opgmodels.ObjectRepoLocation{RepoURL: &repoURL},
		ArtefactFileName:       &fileName,
		ArtefactFileFormat:     &fileFormat,
		ArtefactNotifLink:      &notif,
		ComponentSpec: []opgmodels.ComponentSpec{{
			ComponentName:  "nginx",
			Images:         []opgmodels.FileId{"a11ce000-d05e-4000-8000-000000000001"},
			NumOfInstances: 1,
			RestartPolicy:  "RESTART_POLICY_ALWAYS",
			ComputeResourceProfile: opgmodels.ComputeResourceInfo{
				CpuArchType: "ISA_X86_64",
				Memory:      256,
				NumCPU:      "1",
			},
			// no CommandLineParams: optional, must not break anything
		}},
	}

	body, contentType, err := SerializeUploadArtefactMultipartBody(in)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/fcid/artefact", body)
	req.Header.Set(echo.HeaderContentType, contentType)
	c := echo.New().NewContext(req, httptest.NewRecorder())

	out, err := opgmodels.NewUploadArtefactMultipartBody(c)
	require.NoError(t, err)

	assert.Equal(t, description, *out.ArtefactDescription)
	require.NotNil(t, out.RepoType)
	assert.Equal(t, repoType, *out.RepoType)
	require.NotNil(t, out.ArtefactRepoLocation)
	require.NotNil(t, out.ArtefactRepoLocation.RepoURL)
	assert.Equal(t, repoURL, *out.ArtefactRepoLocation.RepoURL)
	assert.Equal(t, fileName, *out.ArtefactFileName)
	require.NotNil(t, out.ArtefactFileFormat)
	assert.Equal(t, fileFormat, *out.ArtefactFileFormat)
	assert.Equal(t, notif, *out.ArtefactNotifLink)
	require.Len(t, out.ComponentSpec, 1)
	assert.Nil(t, out.ComponentSpec[0].CommandLineParams)
}

// Without a repo location the field must be omitted, not sent as "null".
func TestUploadArtefactMultipartWithoutRepoLocation(t *testing.T) {
	in := opgmodels.UploadArtefactMultipartBody{
		AppProviderId:          "partner_test",
		ArtefactId:             "a11ce000-d05e-4000-8000-000000000002",
		ArtefactName:           "nginxtest_helm",
		ArtefactVersionInfo:    "1.0.0",
		ArtefactVirtType:       "CONTAINER_TYPE",
		ArtefactDescriptorType: "COMPONENTSPEC",
		ComponentSpec:          []opgmodels.ComponentSpec{{ComponentName: "nginx"}},
	}
	body, contentType, err := SerializeUploadArtefactMultipartBody(in)
	require.NoError(t, err)
	v, err := GetFormFieldValueFromReader(body, contentType, "artefactRepoLocation")
	assert.Empty(t, v)
	_ = err // field absent: an error or an empty value are both fine
}

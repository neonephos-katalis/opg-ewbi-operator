package metastore

import (
	"reflect"
	"testing"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

func TestApplyZoneUpdates(t *testing.T) {
	geo := "45.1116,7.6708"
	available := string(v1beta1.ZoneStateAvailable)
	zoneStatus := func(id, s string) []struct {
		Status models.Status         `json:"status"`
		ZoneId models.ZoneIdentifier `json:"zoneId"`
	} {
		return []struct {
			Status models.Status         `json:"status"`
			ZoneId models.ZoneIdentifier `json:"zoneId"`
		}{{Status: models.Status(s), ZoneId: id}}
	}

	tests := []struct {
		name    string
		current []v1beta1.ZoneDetails
		updates models.PartnerStatusLinkJSONRequestBody
		want    []v1beta1.ZoneDetails
	}{
		{
			name: "ZONES/ADD: new zone is AVAILABLE",
			updates: models.PartnerStatusLinkJSONRequestBody{
				AddZones: &[]models.ZoneDetails{{ZoneId: "hospital-01", Geolocation: &geo, GeographyDetails: "Zone Test"}},
			},
			want: []v1beta1.ZoneDetails{{ZoneId: "hospital-01", Geolocation: geo, GeographyDetails: "Zone Test", Status: available}},
		},
		{
			name:    "ZONES/ADD of a known zone does not duplicate it",
			current: []v1beta1.ZoneDetails{{ZoneId: "hospital-01", Status: "LOCKED"}},
			updates: models.PartnerStatusLinkJSONRequestBody{
				AddZones: &[]models.ZoneDetails{{ZoneId: "hospital-01"}},
			},
			want: []v1beta1.ZoneDetails{{ZoneId: "hospital-01", Status: "LOCKED"}},
		},
		{
			name:    "ZONES/STATUS",
			current: []v1beta1.ZoneDetails{{ZoneId: "hospital-01", Status: available}},
			updates: models.PartnerStatusLinkJSONRequestBody{ZoneStatus: func() *[]struct {
				Status models.Status         `json:"status"`
				ZoneId models.ZoneIdentifier `json:"zoneId"`
			} {
				s := zoneStatus("hospital-01", "NOT_AVAILABLE")
				return &s
			}()},
			want: []v1beta1.ZoneDetails{{ZoneId: "hospital-01", Status: "NOT_AVAILABLE"}},
		},
		{
			name:    "ADD and zoneStatus in the same (non-standard) callback: status wins",
			current: nil,
			updates: models.PartnerStatusLinkJSONRequestBody{
				AddZones: &[]models.ZoneDetails{{ZoneId: "z1"}},
				ZoneStatus: func() *[]struct {
					Status models.Status         `json:"status"`
					ZoneId models.ZoneIdentifier `json:"zoneId"`
				} {
					s := zoneStatus("z1", "NOT_AVAILABLE")
					return &s
				}(),
			},
			want: []v1beta1.ZoneDetails{{ZoneId: "z1", Status: "NOT_AVAILABLE"}},
		},
		{
			name:    "ZONES/REMOVE",
			current: []v1beta1.ZoneDetails{{ZoneId: "a"}, {ZoneId: "b"}},
			updates: models.PartnerStatusLinkJSONRequestBody{RemoveZones: &[]models.ZoneIdentifier{"a"}},
			want:    []v1beta1.ZoneDetails{{ZoneId: "b"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := applyZoneUpdates(tt.current, &tt.updates)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("applyZoneUpdates() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

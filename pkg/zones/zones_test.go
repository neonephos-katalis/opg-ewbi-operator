package zones

import (
	"reflect"
	"testing"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

const available = string(v1beta1.ZoneStateAvailable)

func ptr(s string) *string { return &s }

func TestFromAPI(t *testing.T) {
	offered := []models.ZoneDetails{
		{ZoneId: "hospital-01", Geolocation: ptr("45.1116,7.6708"), GeographyDetails: "Zone Test"},
		{ZoneId: "zone-b", GeographyDetails: "no geolocation"},
	}
	current := []v1beta1.ZoneDetails{{ZoneId: "zone-b", Status: "LOCKED"}}

	got := FromAPI(offered, current)
	want := []v1beta1.ZoneDetails{
		{ZoneId: "hospital-01", Geolocation: "45.1116,7.6708", GeographyDetails: "Zone Test", Status: available},
		{ZoneId: "zone-b", GeographyDetails: "no geolocation", Status: "LOCKED"}, // known zone keeps its status
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FromAPI() = %+v, want %+v", got, want)
	}
}

func TestToAPIOmitsEmpty(t *testing.T) {
	if got := ToAPI(nil); got != nil {
		t.Fatalf("ToAPI(nil) = %v, want nil (offeredAvailabilityZones has minItems 1)", got)
	}
	got := ToAPI([]v1beta1.ZoneDetails{{ZoneId: "a", Geolocation: "1,2"}, {ZoneId: "b"}})
	if got == nil || len(*got) != 2 {
		t.Fatalf("ToAPI() = %v, want 2 zones", got)
	}
	if (*got)[0].Geolocation == nil || *(*got)[0].Geolocation != "1,2" || (*got)[1].Geolocation != nil {
		t.Fatalf("ToAPI() geolocation not mapped: %+v", *got)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	s := Take([]v1beta1.ZoneDetails{{ZoneId: "a", Status: available}, {ZoneId: "b"}})
	if got := Decode(s.Encode()); !reflect.DeepEqual(got, s) {
		t.Fatalf("Decode(Encode()) = %v, want %v", got, s)
	}
	if got := Decode("not json"); len(got) != 0 {
		t.Fatalf("Decode(invalid) = %v, want empty", got)
	}
}

func TestDiff(t *testing.T) {
	tests := []struct {
		name     string
		notified Snapshot
		current  []v1beta1.ZoneDetails
		want     Changes
	}{
		{
			name:     "nothing notified yet: add every zone, status only when set",
			notified: Snapshot{},
			current:  []v1beta1.ZoneDetails{{ZoneId: "a"}, {ZoneId: "b", Status: available}},
			want: Changes{
				Add:    []v1beta1.ZoneDetails{{ZoneId: "a"}, {ZoneId: "b", Status: available}},
				Status: []ZoneStatus{{ZoneId: "b", Status: available}},
			},
		},
		{
			name:     "no change",
			notified: Snapshot{"a": "", "b": available},
			current:  []v1beta1.ZoneDetails{{ZoneId: "a"}, {ZoneId: "b", Status: available}},
			want:     Changes{},
		},
		{
			name:     "zone removed and status changed",
			notified: Snapshot{"a": "", "b": available, "c": ""},
			current:  []v1beta1.ZoneDetails{{ZoneId: "b", Status: "LOCKED"}},
			want: Changes{
				Remove: []string{"a", "c"},
				Status: []ZoneStatus{{ZoneId: "b", Status: "LOCKED"}},
			},
		},
		{
			name:     "status cleared (unsubscribed): not notified, the zone is still offered",
			notified: Snapshot{"a": available},
			current:  []v1beta1.ZoneDetails{{ZoneId: "a"}},
			want:     Changes{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Diff(tt.notified, tt.current)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Diff() = %+v, want %+v", got, tt.want)
			}
			if got.Empty() != tt.want.Empty() {
				t.Fatalf("Empty() = %v", got.Empty())
			}
		})
	}
}

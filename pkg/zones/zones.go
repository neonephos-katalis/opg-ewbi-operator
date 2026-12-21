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

// Package zones converts the availability zones offered by a host between the GSMA EWBI
// model (ZoneDetails) and the Federation CR (status.zoneDetails), and computes what a host
// has to notify to its guest when they change.
//
// Zone status in status.zoneDetails:
//   - on the HOST it is set by the operator of the platform (or by a zone subscription,
//     AVAILABLE); an empty status means "offered, no specific status".
//   - on the GUEST it mirrors what the host notified: a zone received in the federation
//     response or in a ZONES/ADD callback is AVAILABLE until a ZONES/STATUS callback says
//     otherwise.
package zones

import (
	"encoding/json"
	"sort"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/ewbi/models"
	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

// FromAPI converts the zones offered by the host (federation response, partner details or
// ZONES/ADD callback) into the guest status. Zones already known keep their status; new
// zones are AVAILABLE.
func FromAPI(offered []models.ZoneDetails, current []v1beta1.ZoneDetails) []v1beta1.ZoneDetails {
	known := make(map[string]string, len(current))
	for _, z := range current {
		known[z.ZoneId] = z.Status
	}
	res := make([]v1beta1.ZoneDetails, 0, len(offered))
	for _, z := range offered {
		status, ok := known[z.ZoneId]
		if !ok || status == "" {
			status = string(v1beta1.ZoneStateAvailable)
		}
		res = append(res, v1beta1.ZoneDetails{
			ZoneId:           z.ZoneId,
			Geolocation:      valueOrEmpty(z.Geolocation),
			GeographyDetails: z.GeographyDetails,
			Status:           status,
		})
	}
	return res
}

// ToAPI converts the zones of a federation to the GSMA model. It returns nil when there
// are no zones: offeredAvailabilityZones / addZones have minItems 1 in the GSMA spec, so
// the field must be omitted rather than sent as an empty array.
func ToAPI(zones []v1beta1.ZoneDetails) *[]models.ZoneDetails {
	if len(zones) == 0 {
		return nil
	}
	res := make([]models.ZoneDetails, 0, len(zones))
	for _, z := range zones {
		d := models.ZoneDetails{ZoneId: z.ZoneId, GeographyDetails: z.GeographyDetails}
		if z.Geolocation != "" {
			geo := z.Geolocation
			d.Geolocation = &geo
		}
		res = append(res, d)
	}
	return &res
}

// Snapshot is what a host has already notified to its guest: zoneId -> status.
type Snapshot map[string]string

// Take returns the snapshot of the given zones.
func Take(zones []v1beta1.ZoneDetails) Snapshot {
	s := make(Snapshot, len(zones))
	for _, z := range zones {
		s[z.ZoneId] = z.Status
	}
	return s
}

// Encode serializes the snapshot (stored in an annotation of the HOST federation).
func (s Snapshot) Encode() string {
	b, _ := json.Marshal(s) // map[string]string cannot fail
	return string(b)
}

// Decode parses an encoded snapshot. An empty or invalid value is an empty snapshot,
// so that every zone is notified again.
func Decode(v string) Snapshot {
	s := Snapshot{}
	if v == "" {
		return s
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return Snapshot{}
	}
	return s
}

// Changes are the notifications a host has to send, one GSMA callback each:
// ZONES/ADD, ZONES/REMOVE and ZONES/STATUS.
type Changes struct {
	Add    []v1beta1.ZoneDetails
	Remove []string
	Status []ZoneStatus
}

// ZoneStatus is a zone whose status has to be notified.
type ZoneStatus struct {
	ZoneId string
	Status string
}

// Empty reports whether there is nothing to notify.
func (c Changes) Empty() bool {
	return len(c.Add) == 0 && len(c.Remove) == 0 && len(c.Status) == 0
}

// Diff compares the zones of the HOST federation with what was already notified.
//   - zones not notified yet are added; their status is also notified when it is set;
//   - notified zones that disappeared are removed;
//   - zones whose status changed get a status notification (an empty status is not
//     notified: it only means "offered").
func Diff(notified Snapshot, current []v1beta1.ZoneDetails) Changes {
	var c Changes
	present := make(map[string]bool, len(current))
	for _, z := range current {
		present[z.ZoneId] = true
		old, wasNotified := notified[z.ZoneId]
		if !wasNotified {
			c.Add = append(c.Add, z)
		}
		if z.Status != "" && (!wasNotified || old != z.Status) {
			c.Status = append(c.Status, ZoneStatus{ZoneId: z.ZoneId, Status: z.Status})
		}
	}
	for id := range notified {
		if !present[id] {
			c.Remove = append(c.Remove, id)
		}
	}
	sort.Strings(c.Remove)
	return c
}

func valueOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

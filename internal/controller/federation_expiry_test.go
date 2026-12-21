package controller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/neonephos-katalis/opg-ewbi-operator/api/operator/v1beta1"
)

func hostFedWithDates(state v1beta1.FederationState, expiry, renewal time.Time) *v1beta1.Federation {
	fed := &v1beta1.Federation{}
	fed.Status.State = state
	if !expiry.IsZero() {
		fed.Status.FederationExpiryDate = metav1.NewTime(expiry)
	}
	if !renewal.IsZero() {
		fed.Status.FederationRenewalDate = metav1.NewTime(renewal)
	}
	return fed
}

func TestSetValidity(t *testing.T) {
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	fed := &v1beta1.Federation{}
	fed.SetValidity(start)
	assert.True(t, fed.Status.FederationExpiryDate.Time.Equal(start.Add(v1beta1.FederationValidity)))
	assert.True(t, fed.Status.FederationRenewalDate.Time.Equal(start.Add(v1beta1.FederationValidity-v1beta1.FederationRenewalLead)))
}

func TestFederationExpiry(t *testing.T) {
	r := &FederationReconciler{}
	now := time.Now()

	t.Run("valid federation requeues for the next date", func(t *testing.T) {
		fed := hostFedWithDates(v1beta1.FederationStateAvailable, now.Add(2*time.Hour), now.Add(time.Hour))
		res, stop := r.federationExpiry(fed)
		assert.False(t, stop)
		assert.Equal(t, v1beta1.FederationStateAvailable, fed.Status.State)
		// requeue for the renewal date (the closest one)
		assert.InDelta(t, time.Hour.Seconds(), res.RequeueAfter.Seconds(), 5)
	})

	t.Run("expired federation is LOCKED and keeps its expiry date", func(t *testing.T) {
		expiry := now.Add(-time.Minute)
		fed := hostFedWithDates(v1beta1.FederationStateAvailable, expiry, time.Time{})
		_, stop := r.federationExpiry(fed)
		assert.True(t, stop)
		assert.Equal(t, v1beta1.FederationStateLocked, fed.Status.State)
		assert.False(t, fed.Status.FederationExpiryDate.IsZero(), "the expiry date must not be cleared")
		assert.True(t, fed.Status.FederationExpiryDate.Time.Equal(metav1.NewTime(expiry).Time))
	})

	t.Run("automatic renewal is not lost when the reconcile comes after both dates", func(t *testing.T) {
		// renewal 1h ago, expiry 30m ago: the renewal extends the expiry to renewal+24h (in the future)
		renewal := now.Add(-time.Hour)
		fed := hostFedWithDates(v1beta1.FederationStateAvailable, now.Add(-30*time.Minute), renewal)
		res, stop := r.federationExpiry(fed)
		assert.False(t, stop)
		assert.Equal(t, v1beta1.FederationStateAvailable, fed.Status.State)
		assert.True(t, fed.Status.FederationRenewalDate.IsZero(), "the automatic renewal happens only once")
		assert.True(t, fed.Status.FederationExpiryDate.Time.After(now))
		assert.Greater(t, res.RequeueAfter, time.Duration(0))
	})

	t.Run("a LOCKED federation stays LOCKED", func(t *testing.T) {
		fed := hostFedWithDates(v1beta1.FederationStateLocked, now.Add(-time.Hour), time.Time{})
		_, stop := r.federationExpiry(fed)
		assert.True(t, stop)
		assert.Equal(t, v1beta1.FederationStateLocked, fed.Status.State)
	})
}

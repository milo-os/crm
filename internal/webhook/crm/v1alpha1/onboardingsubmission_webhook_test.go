// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func TestOnboardingSubmissionWebhook(t *testing.T) {
	webhook := &onboardingSubmissionWebhook{reader: emptyReader(t)}
	submission := &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-onboarding-jane"},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef: crmv1alpha1.OrganizationOnboardingReference{Name: "acme-onboarding"},
			InvitationRef: crmv1alpha1.OnboardingInvitationReference{Name: "acme-onboarding-jane"},
		},
	}

	_, err := webhook.ValidateCreate(context.Background(), submission)
	assertInvalid(t, err, "OnboardingSubmission", "acme-onboarding-jane")
	if _, err := webhook.ValidateUpdate(context.Background(), submission, submission); err != nil {
		t.Errorf("unchanged update: unexpected error %v", err)
	}
}

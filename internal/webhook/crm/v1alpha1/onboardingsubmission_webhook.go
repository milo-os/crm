// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
	validation "go.miloapis.com/crm/internal/validation/crm"
)

// +kubebuilder:webhook:path=/validate-crm-miloapis-com-v1alpha1-onboardingsubmission,mutating=false,failurePolicy=fail,sideEffects=None,groups=crm.miloapis.com,resources=onboardingsubmissions;onboardingsubmissions/status,verbs=create;update,versions=v1alpha1,name=vonboardingsubmission.crm.miloapis.com,admissionReviewVersions=v1,serviceName=crm-webhook

// onboardingSubmissionWebhook checks that a submission belongs to an existing
// invitation of an existing onboarding, and that it only has invoice details
// when the onboarding bills by invoice. Who may write it is IAM's job: CRM
// creates it, the customer updates their own, and staff only read it.
type onboardingSubmissionWebhook struct {
	reader client.Reader
}

var _ admission.Validator[*crmv1alpha1.OnboardingSubmission] = &onboardingSubmissionWebhook{}

func (w *onboardingSubmissionWebhook) ValidateCreate(ctx context.Context, submission *crmv1alpha1.OnboardingSubmission) (admission.Warnings, error) {
	return nil, invalid("OnboardingSubmission", submission.Name, validation.ValidateOnboardingSubmissionCreate(ctx, w.reader, submission))
}

func (w *onboardingSubmissionWebhook) ValidateUpdate(ctx context.Context, oldSubmission, newSubmission *crmv1alpha1.OnboardingSubmission) (admission.Warnings, error) {
	return nil, invalid("OnboardingSubmission", newSubmission.Name, validation.ValidateOnboardingSubmissionUpdate(ctx, w.reader, oldSubmission, newSubmission))
}

// ValidateDelete isn't called. No one deletes submissions directly; the
// garbage collector deletes them with their invitation.
func (w *onboardingSubmissionWebhook) ValidateDelete(context.Context, *crmv1alpha1.OnboardingSubmission) (admission.Warnings, error) {
	return nil, nil
}

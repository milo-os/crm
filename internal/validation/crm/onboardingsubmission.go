// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// ValidateOnboardingSubmissionCreate rejects a submission that isn't named
// after its invitation, whose invitation or onboarding doesn't exist, whose
// invitation is for another onboarding, that is owned by anything but its
// invitation, or that has invoice details when the onboarding doesn't bill by
// invoice. CRM creates submissions; the references can't change afterwards,
// so they are only checked here.
func ValidateOnboardingSubmissionCreate(ctx context.Context, c client.Reader, submission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	var allErrs field.ErrorList
	spec := field.NewPath("spec")

	if submission.Name != submission.Spec.InvitationRef.Name {
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadata", "name"), submission.Name,
			fmt.Sprintf("must be the invitation's name, %q: an invitation has one submission", submission.Spec.InvitationRef.Name)))
	}

	path := spec.Child("invitationRef")
	invitation := &crmv1alpha1.OnboardingInvitation{}
	invitationErrs := get(ctx, c, path.Child("name"), "OnboardingInvitation", submission.Spec.InvitationRef.Name, invitation)
	allErrs = append(allErrs, invitationErrs...)
	allErrs = append(allErrs, validateOwnedOnlyBy(submission.OwnerReferences, "OnboardingInvitation", submission.Spec.InvitationRef.Name)...)
	if len(invitationErrs) == 0 && invitation.Spec.OnboardingRef != submission.Spec.OnboardingRef {
		allErrs = append(allErrs, field.Invalid(path.Child("name"), invitation.Name, fmt.Sprintf(
			"OnboardingInvitation is for onboarding %q, not %q", invitation.Spec.OnboardingRef.Name, submission.Spec.OnboardingRef.Name)))
	}

	onboarding, onboardingErrs := getOnboarding(ctx, c, spec.Child("onboardingRef"), submission.Spec.OnboardingRef)
	allErrs = append(allErrs, onboardingErrs...)
	if len(onboardingErrs) == 0 {
		allErrs = append(allErrs, invoiceDetailsAllowed(onboarding, submission)...)
	}
	return allErrs
}

// ValidateOnboardingSubmissionUpdate rejects changing the owner references,
// and invoice details when the onboarding doesn't bill by invoice. The schema
// keeps the references from changing and locks the spec once submitted; the
// terms are in status, which only CRM writes.
func ValidateOnboardingSubmissionUpdate(ctx context.Context, c client.Reader, oldSubmission, newSubmission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	allErrs := validateOwnersUnchanged(oldSubmission.OwnerReferences, newSubmission.OwnerReferences)

	if invoiceOf(newSubmission) != nil && !equality.Semantic.DeepEqual(invoiceOf(newSubmission), invoiceOf(oldSubmission)) {
		onboarding, errs := getOnboarding(ctx, c, field.NewPath("spec", "onboardingRef"), newSubmission.Spec.OnboardingRef)
		if len(errs) > 0 {
			return append(allErrs, errs...)
		}
		allErrs = append(allErrs, invoiceDetailsAllowed(onboarding, newSubmission)...)
	}
	return allErrs
}

// invoiceDetailsAllowed reports invoice details on a submission whose
// onboarding doesn't bill by invoice. The payment arrangement is in the
// submission's status, so the schema can't check it.
func invoiceDetailsAllowed(onboarding *crmv1alpha1.OrganizationOnboarding, submission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	if invoiceOf(submission) == nil || onboarding.Spec.Billing.PaymentArrangement == crmv1alpha1.PaymentArrangementInvoice {
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("spec", "billing", "invoice"), fmt.Sprintf(
		"invoice details can only be set when the payment arrangement is Invoice, not %s", onboarding.Spec.Billing.PaymentArrangement))}
}

func invoiceOf(submission *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingInvoiceDetails {
	if submission.Spec.Billing == nil {
		return nil
	}
	return submission.Spec.Billing.Invoice
}

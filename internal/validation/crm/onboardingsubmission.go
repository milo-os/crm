// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"strings"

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

// ValidateOnboardingSubmissionUpdate rejects changing the owner references;
// any change to the spec, the customer's, unless the submission's invitation
// is the onboarding's current one and is redeemed; submitting without the
// required details; and invoice details when the onboarding doesn't bill by
// invoice. The schema keeps the references from changing and locks the spec
// once submitted; the terms are in status, which only CRM writes.
func ValidateOnboardingSubmissionUpdate(ctx context.Context, c client.Reader, oldSubmission, newSubmission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	allErrs := validateOwnersUnchanged(oldSubmission.OwnerReferences, newSubmission.OwnerReferences)

	if !equality.Semantic.DeepEqual(oldSubmission.Spec, newSubmission.Spec) {
		allErrs = append(allErrs, invitationIsCurrent(ctx, c, newSubmission)...)
	}
	if newSubmission.Spec.Submitted && !oldSubmission.Spec.Submitted {
		allErrs = append(allErrs, requiredDetails(newSubmission)...)
	}

	if invoiceOf(newSubmission) != nil && !equality.Semantic.DeepEqual(invoiceOf(newSubmission), invoiceOf(oldSubmission)) {
		onboarding, errs := getOnboarding(ctx, c, field.NewPath("spec", "onboardingRef"), newSubmission.Spec.OnboardingRef)
		if len(errs) > 0 {
			return append(allErrs, errs...)
		}
		allErrs = append(allErrs, invoiceDetailsAllowed(onboarding, newSubmission)...)
	}
	return allErrs
}

// invitationIsCurrent reports a submission whose invitation the customer
// can't work on: one that isn't redeemed, has ended, or is no longer the
// onboarding's current invitation. Ending an invitation deletes its binding,
// so this is the backstop: every customer write is checked against the
// current invitation.
func invitationIsCurrent(ctx context.Context, c client.Reader, submission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	path := field.NewPath("spec", "invitationRef", "name")
	invitation := &crmv1alpha1.OnboardingInvitation{}
	if errs := get(ctx, c, path, "OnboardingInvitation", submission.Spec.InvitationRef.Name, invitation); len(errs) > 0 {
		return errs
	}
	if invitation.Spec.Revoked || invitation.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed {
		return field.ErrorList{field.Forbidden(path, fmt.Sprintf(
			"the invitation is %s, not Redeemed; only a redeemed invitation's submission can be changed", phaseOf(invitation)))}
	}
	onboarding, errs := getOnboarding(ctx, c, field.NewPath("spec", "onboardingRef"), submission.Spec.OnboardingRef)
	if len(errs) > 0 {
		return errs
	}
	if ref := onboarding.Status.CurrentInvitationRef; ref == nil || ref.Name != invitation.Name {
		return field.ErrorList{field.Forbidden(path, "the invitation is no longer the onboarding's current one")}
	}
	return nil
}

func phaseOf(invitation *crmv1alpha1.OnboardingInvitation) string {
	if invitation.Spec.Revoked {
		return string(crmv1alpha1.InvitationPhaseRevoked)
	}
	if invitation.Status.Phase == "" {
		return string(crmv1alpha1.InvitationPhasePending)
	}
	return string(invitation.Status.Phase)
}

// requiredDetails reports what a submission must have before it can be
// submitted: the organization's display name, a billing contact with a name
// and an email, and a country on any address, which Milo and Billing need to
// create the organization and billing account.
func requiredDetails(submission *crmv1alpha1.OnboardingSubmission) field.ErrorList {
	var allErrs field.ErrorList
	spec := field.NewPath("spec")
	if d := submission.Spec.OrganizationDetails; d == nil || strings.TrimSpace(d.DisplayName) == "" {
		allErrs = append(allErrs, field.Required(spec.Child("organizationDetails", "displayName"), "required to submit"))
	}
	var contact *crmv1alpha1.OnboardingBillingContactInfo
	if submission.Spec.Billing != nil {
		contact = submission.Spec.Billing.ContactInfo
	}
	path := spec.Child("billing", "contactInfo")
	if contact == nil || strings.TrimSpace(contact.Name) == "" {
		allErrs = append(allErrs, field.Required(path.Child("name"), "required to submit"))
	}
	if contact == nil || strings.TrimSpace(contact.Email) == "" {
		allErrs = append(allErrs, field.Required(path.Child("email"), "required to submit"))
	}
	// Milo and Billing refuse an address without a country.
	if contact != nil && contact.Address != nil && contact.Address.Country == "" {
		allErrs = append(allErrs, field.Required(path.Child("address", "country"), "required to submit when an address is given"))
	}
	if d := submission.Spec.OrganizationDetails; d != nil && d.ContactInfo != nil && d.ContactInfo.Address != nil && d.ContactInfo.Address.Country == "" {
		allErrs = append(allErrs, field.Required(spec.Child("organizationDetails", "contactInfo", "address", "country"), "required to submit when an address is given"))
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

// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// ValidateOnboardingInvitationCreate rejects an invitation whose onboarding
// or Person doesn't exist, whose onboarding is cancelled, submitted, or
// complete, whose Person doesn't work for the onboarding's
// Company or couldn't clean the invitation up (see personKeepsInvitations),
// whose recipientEmail isn't the Person's email, that is owned by
// anything but its onboarding, or whose recorded inviter isn't the User who
// asked to create it. The spec can't be changed afterwards, so it is only
// checked here; the Person's email may change later, and the invitation keeps
// the address it was sent to.
//
// requester is the requesting User's name (the admission request's
// UserInfo.UID), or empty when the request has none. The defaulting webhook
// records it as the inviter; checking it again here means a missing or
// misconfigured defaulter refuses the request instead of storing the
// client's value.
func ValidateOnboardingInvitationCreate(ctx context.Context, c client.Reader, invitation *crmv1alpha1.OnboardingInvitation, requester string) field.ErrorList {
	var allErrs field.ErrorList
	spec := field.NewPath("spec")

	allErrs = append(allErrs, recordedRequester(ctx, c, spec.Child("inviterRef"), invitation.Spec.InviterRef, requester)...)

	onboarding, onboardingErrs := getOnboarding(ctx, c, spec.Child("onboardingRef"), invitation.Spec.OnboardingRef)
	allErrs = append(allErrs, onboardingErrs...)
	if len(onboardingErrs) == 0 {
		allErrs = append(allErrs, acceptsInvitations(spec.Child("onboardingRef", "name"), onboarding)...)
	}
	allErrs = append(allErrs, validateOwnedOnlyBy(invitation.OwnerReferences, "OrganizationOnboarding", invitation.Spec.OnboardingRef.Name)...)

	path := spec.Child("personRef")
	person, personErrs := getPerson(ctx, c, path, invitation.Spec.PersonRef)
	allErrs = append(allErrs, personErrs...)
	if len(personErrs) == 0 {
		allErrs = append(allErrs, personKeepsInvitations(path.Child("name"), person)...)
	}

	if len(personErrs) == 0 && !sameEmail(invitation.Spec.RecipientEmail, person.Spec.Email) {
		allErrs = append(allErrs, field.Invalid(spec.Child("recipientEmail"), invitation.Spec.RecipientEmail,
			"must be the Person's email, "+person.Spec.Email))
	}

	if len(onboardingErrs) == 0 && len(personErrs) == 0 {
		allErrs = append(allErrs, personOfCompany(path.Child("name"), person, onboarding.Spec.CompanyRef.Name, "onboarding")...)
	}
	return allErrs
}

// personKeepsInvitations rejects a Person who couldn't clean up a new
// invitation, so it could outlive them: one being deleted, whose invitations
// CRM may already have deleted, or one CRM's Person controller hasn't given
// its finalizer yet, such as a Person created a moment ago.
func personKeepsInvitations(path *field.Path, person *crmv1alpha1.Person) field.ErrorList {
	switch {
	case !person.DeletionTimestamp.IsZero():
		return field.ErrorList{field.Invalid(path, person.Name, "the Person is being deleted")}
	case !slices.Contains(person.Finalizers, crmv1alpha1.PersonInvitationsFinalizer):
		return field.ErrorList{field.Invalid(path, person.Name, fmt.Sprintf(
			"the Person doesn't have the %s finalizer yet; CRM adds it shortly, so try again", crmv1alpha1.PersonInvitationsFinalizer))}
	}
	return nil
}

// ValidateOnboardingInvitationUpdate rejects changing the owner references,
// revoking an invitation the customer already submitted with (or whose
// onboarding is already Completing or Complete), and checks the User CRM
// records as the redeemer when it changes: they must exist, have
// recipientEmail as their email, and have verified it, since only they may
// redeem it. The schema keeps the rest of the spec from changing.
func ValidateOnboardingInvitationUpdate(ctx context.Context, c client.Reader, oldInvitation, newInvitation *crmv1alpha1.OnboardingInvitation) field.ErrorList {
	allErrs := validateOwnersUnchanged(oldInvitation.OwnerReferences, newInvitation.OwnerReferences)
	status := field.NewPath("status")

	if !oldInvitation.Spec.Revoked && newInvitation.Spec.Revoked {
		allErrs = append(allErrs, canRevokeInvitation(ctx, c, field.NewPath("spec", "revoked"), newInvitation)...)
	}

	if ref := newInvitation.Status.RedeemedUserRef; ref != nil && !sameUser(ref, oldInvitation.Status.RedeemedUserRef) {
		path := status.Child("redeemedUserRef", "name")
		user, errs := getUser(ctx, c, status.Child("redeemedUserRef"), *ref)
		if len(errs) > 0 {
			return append(allErrs, errs...)
		}
		allErrs = append(allErrs, redeemerMatches(path, user, newInvitation.Spec.RecipientEmail)...)
	}

	return allErrs
}

// canRevokeInvitation rejects revoking an invitation after the customer has
// already submitted with it, or once its onboarding is already Completing or
// Complete. Revoking a redeemed invitation that hasn't been submitted yet is
// still allowed so staff can replace the recipient while preserving the draft.
func canRevokeInvitation(ctx context.Context, c client.Reader, path *field.Path, invitation *crmv1alpha1.OnboardingInvitation) field.ErrorList {
	submission := &crmv1alpha1.OnboardingSubmission{}
	err := c.Get(ctx, client.ObjectKey{Name: invitation.Name}, submission)
	switch {
	case err == nil && submission.Spec.Submitted:
		return field.ErrorList{field.Invalid(path, invitation.Spec.Revoked,
			"the customer has already submitted with this invitation")}
	case err != nil && !apierrors.IsNotFound(err):
		return field.ErrorList{field.InternalError(path, fmt.Errorf("reading OnboardingSubmission %q: %w", invitation.Name, err))}
	}

	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	err = c.Get(ctx, client.ObjectKey{Name: invitation.Spec.OnboardingRef.Name}, onboarding)
	switch {
	case err == nil && (onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseCompleting || onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseComplete):
		return field.ErrorList{field.Invalid(path, invitation.Spec.Revoked,
			fmt.Sprintf("the onboarding is %s; its invitation can't be revoked", onboarding.Status.Phase))}
	case err != nil && !apierrors.IsNotFound(err):
		return field.ErrorList{field.InternalError(path, fmt.Errorf("reading OrganizationOnboarding %q: %w", invitation.Spec.OnboardingRef.Name, err))}
	}
	return nil
}

// redeemerMatches reports a User whose email isn't the invitation's
// recipient email, or who hasn't verified it.
func redeemerMatches(path *field.Path, user *iamv1alpha1.User, recipientEmail string) field.ErrorList {
	if !sameEmail(user.Spec.Email, recipientEmail) {
		return field.ErrorList{field.Invalid(path, user.Name,
			"User's email isn't the invitation's recipientEmail")}
	}
	if user.Status.EmailVerification != iamv1alpha1.EmailVerificationStateVerified {
		return field.ErrorList{field.Invalid(path, user.Name,
			"User hasn't verified their email")}
	}
	return nil
}

// sameEmail compares two email addresses, ignoring case and surrounding
// spaces.
func sameEmail(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// recordedRequester checks a field the defaulting webhook records from the
// request: it must name the requesting User, and that User must exist. A
// request without a User records nothing.
func recordedRequester(ctx context.Context, c client.Reader, path *field.Path, ref *crmv1alpha1.UserReference, requester string) field.ErrorList {
	switch {
	case requester == "" && ref == nil:
		return nil
	case requester == "":
		return field.ErrorList{field.Forbidden(path, "is recorded from the requesting User; this request has none")}
	case ref == nil || ref.Name != requester:
		return field.ErrorList{field.Forbidden(path, fmt.Sprintf("must be the requesting User %q, which CRM records", requester))}
	}
	_, errs := getUser(ctx, c, path, *ref)
	return errs
}

// acceptsInvitations reports an onboarding that can no longer be sent: one
// staff cancelled, or one the customer already submitted.
func acceptsInvitations(path *field.Path, onboarding *crmv1alpha1.OrganizationOnboarding) field.ErrorList {
	switch {
	case onboarding.Spec.Cancelled || onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseCancelled:
		return field.ErrorList{field.Invalid(path, onboarding.Name, "the onboarding is cancelled; start a new onboarding")}
	case onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseCompleting || onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseComplete:
		return field.ErrorList{field.Invalid(path, onboarding.Name, fmt.Sprintf("the onboarding is %s; it can't be sent again", onboarding.Status.Phase))}
	}
	return nil
}

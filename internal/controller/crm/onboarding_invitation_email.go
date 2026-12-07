// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// The invitation email is a Milo notification Email, rendered from
// InvitationEmailTemplate. It is named after the invitation's UID, so it is sent at
// most once, and CRM mirrors its Delivered condition onto the invitation.

// ensureInvitationEmail creates the invitation's Email if it doesn't exist.
// Creating it again is AlreadyExists, so a retried send never emails twice.
func (r *OnboardingReconciler) ensureInvitationEmail(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, invitation *crmv1alpha1.OnboardingInvitation, expiresAt time.Time) error {
	key := types.NamespacedName{Namespace: r.EmailNamespace, Name: EmailName(invitation)}
	err := r.APIReader.Get(ctx, key, &notificationv1alpha1.Email{})
	switch {
	case err == nil:
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("reading Email %s: %w", key.Name, err)
	}

	variables, err := r.invitationEmailVariables(ctx, onboarding, invitation, expiresAt)
	if err != nil {
		return err
	}
	email := &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{
			Name:      key.Name,
			Namespace: key.Namespace,
			Annotations: map[string]string{
				onboardingAnnotation: onboarding.Name,
				invitationAnnotation: invitation.Name,
			},
		},
		Spec: notificationv1alpha1.EmailSpec{
			TemplateRef: notificationv1alpha1.TemplateReference{Name: r.InvitationEmailTemplate},
			Recipient:   notificationv1alpha1.EmailRecipient{EmailAddress: invitation.Spec.RecipientEmail},
			Variables:   variables,
		},
	}
	if err := r.Client.Create(ctx, email); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating Email %s: %w", key.Name, err)
	}
	log.FromContext(ctx).Info("emailed invitation", "invitation", invitation.Name, "email", key.Name)
	return nil
}

// invitationEmailVariables are the values the invitation template renders.
func (r *OnboardingReconciler) invitationEmailVariables(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, invitation *crmv1alpha1.OnboardingInvitation, expiresAt time.Time) ([]notificationv1alpha1.EmailVariable, error) {
	recipient, err := r.recipientName(ctx, invitation)
	if err != nil {
		return nil, err
	}
	organization, err := r.organizationDisplayName(ctx, onboarding)
	if err != nil {
		return nil, err
	}
	inviter, err := r.inviterName(ctx, invitation)
	if err != nil {
		return nil, err
	}
	return []notificationv1alpha1.EmailVariable{
		{Name: "RecipientName", Value: recipient},
		{Name: "OrganizationDisplayName", Value: organization},
		{Name: "InviterName", Value: inviter},
		{Name: "OnboardingURL", Value: strings.TrimSuffix(r.OnboardingURL, "/") + "/" + invitation.Name},
		{Name: "ExpiresAt", Value: expiresAt.UTC().Format("January 2, 2006")},
	}, nil
}

// recipientName is the Person's given name, or the recipient email if the
// Person has none or is gone.
func (r *OnboardingReconciler) recipientName(ctx context.Context, invitation *crmv1alpha1.OnboardingInvitation) (string, error) {
	person := &crmv1alpha1.Person{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: invitation.Spec.PersonRef.Name}, person); err != nil {
		if apierrors.IsNotFound(err) {
			return invitation.Spec.RecipientEmail, nil
		}
		return "", fmt.Errorf("reading Person %s: %w", invitation.Spec.PersonRef.Name, err)
	}
	if person.Spec.GivenName != "" {
		return person.Spec.GivenName, nil
	}
	return invitation.Spec.RecipientEmail, nil
}

// organizationDisplayName is the organization name staff proposed, or the
// Company's display name.
func (r *OnboardingReconciler) organizationDisplayName(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) (string, error) {
	if details := onboarding.Spec.OrganizationDetails; details != nil && details.DisplayName != "" {
		return details.DisplayName, nil
	}
	company := &crmv1alpha1.Company{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: onboarding.Spec.CompanyRef.Name}, company); err != nil {
		if apierrors.IsNotFound(err) {
			return onboarding.Spec.CompanyRef.Name, nil
		}
		return "", fmt.Errorf("reading Company %s: %w", onboarding.Spec.CompanyRef.Name, err)
	}
	return company.Spec.DisplayName, nil
}

// inviterName is the staff User who sent the invitation, or "Datum".
func (r *OnboardingReconciler) inviterName(ctx context.Context, invitation *crmv1alpha1.OnboardingInvitation) (string, error) {
	if invitation.Spec.InviterRef == nil {
		return "Datum", nil
	}
	user := &iamv1alpha1.User{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: invitation.Spec.InviterRef.Name}, user); err != nil {
		if apierrors.IsNotFound(err) {
			return "Datum", nil
		}
		return "", fmt.Errorf("reading User %s: %w", invitation.Spec.InviterRef.Name, err)
	}
	return formatUserDisplayName(user), nil
}

// syncInvitationDelivery mirrors the Delivered condition of the invitation's
// Email onto the invitation, so staff see whether it arrived.
func (r *OnboardingReconciler) syncInvitationDelivery(ctx context.Context, current *invitationState) error {
	if needsSending(current) {
		return nil
	}

	email := &notificationv1alpha1.Email{}
	switch err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: r.EmailNamespace, Name: EmailName(current.OnboardingInvitation)}, email); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("reading Email of %s: %w", current.Name, err)
	}

	delivered := apimeta.FindStatusCondition(email.Status.Conditions, crmv1alpha1.ConditionDelivered)
	if delivered == nil || sameOutcome(apimeta.FindStatusCondition(current.Status.Conditions, crmv1alpha1.ConditionDelivered), delivered) {
		return nil
	}

	apimeta.SetStatusCondition(&current.Status.Conditions, metav1.Condition{
		Type:               crmv1alpha1.ConditionDelivered,
		Status:             delivered.Status,
		ObservedGeneration: current.Generation,
		LastTransitionTime: delivered.LastTransitionTime,
		Reason:             delivered.Reason,
		Message:            delivered.Message,
	})
	return r.saveInvitationStatus(ctx, current, "recording the delivery of")
}

// sameOutcome reports whether two conditions say the same thing.
func sameOutcome(a, b *metav1.Condition) bool {
	return a != nil && b != nil && a.Status == b.Status && a.Reason == b.Reason && a.Message == b.Message
}

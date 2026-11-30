// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
	validation "go.miloapis.com/crm/internal/validation/crm"
)

// +kubebuilder:webhook:path=/validate-crm-miloapis-com-v1alpha1-onboardinginvitation,mutating=false,failurePolicy=fail,sideEffects=None,groups=crm.miloapis.com,resources=onboardinginvitations;onboardinginvitations/status,verbs=create;update,versions=v1alpha1,name=vonboardinginvitation.crm.miloapis.com,admissionReviewVersions=v1,serviceName=crm-webhook

// onboardingInvitationWebhook checks an invitation's onboarding and Person,
// that the Person works for the onboarding's Company, and that the recorded
// inviter is the requester. On update, which includes CRM's status writes, it
// checks the User who redeemed it; the spec's schema rules keep the rest from
// changing.
type onboardingInvitationWebhook struct {
	reader client.Reader
}

var _ admission.Validator[*crmv1alpha1.OnboardingInvitation] = &onboardingInvitationWebhook{}

func (w *onboardingInvitationWebhook) ValidateCreate(ctx context.Context, invitation *crmv1alpha1.OnboardingInvitation) (admission.Warnings, error) {
	return nil, invalid("OnboardingInvitation", invitation.Name, validation.ValidateOnboardingInvitationCreate(ctx, w.reader, invitation, requester(ctx)))
}

func (w *onboardingInvitationWebhook) ValidateUpdate(ctx context.Context, oldInvitation, newInvitation *crmv1alpha1.OnboardingInvitation) (admission.Warnings, error) {
	return nil, invalid("OnboardingInvitation", newInvitation.Name, validation.ValidateOnboardingInvitationUpdate(ctx, w.reader, oldInvitation, newInvitation))
}

// ValidateDelete isn't called. Staff can't delete invitations; CRM deletes a
// deleted Person's invitations, and the garbage collector deletes an
// onboarding's.
func (w *onboardingInvitationWebhook) ValidateDelete(context.Context, *crmv1alpha1.OnboardingInvitation) (admission.Warnings, error) {
	return nil, nil
}

// recordInviter records the requesting User as the invitation's inviter,
// replacing anything the client sent, so the inviter can't be forged. A
// request without a User records none.
func recordInviter(_ context.Context, req admission.Request, obj *unstructured.Unstructured) error {
	if req.UserInfo.UID == "" {
		unstructured.RemoveNestedField(obj.Object, "spec", "inviterRef")
		return nil
	}
	return unstructured.SetNestedMap(obj.Object, map[string]any{"name": req.UserInfo.UID}, "spec", "inviterRef")
}

// defaultRecipientEmail copies the Person's email into an invitation created
// without one. A missing Person is left to the validating webhook.
func defaultRecipientEmail(reader client.Reader) defaultStep {
	return func(ctx context.Context, _ admission.Request, obj *unstructured.Unstructured) error {
		if email, _, _ := unstructured.NestedString(obj.Object, "spec", "recipientEmail"); email != "" {
			return nil
		}
		name, _, _ := unstructured.NestedString(obj.Object, "spec", "personRef", "name")
		if name == "" {
			return nil
		}
		person := &crmv1alpha1.Person{}
		if err := reader.Get(ctx, client.ObjectKey{Name: name}, person); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("reading Person %q: %w", name, err)
		}
		return unstructured.SetNestedField(obj.Object, person.Spec.Email, "spec", "recipientEmail")
	}
}

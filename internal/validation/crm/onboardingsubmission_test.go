// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// submission is the submission CRM creates for an invitation, named after it
// and owned by it.
func submission(onboarding, invitation string) *crmv1alpha1.OnboardingSubmission {
	return &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: invitation, OwnerReferences: []metav1.OwnerReference{ownerRef("OnboardingInvitation", invitation)}},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef: crmv1alpha1.OrganizationOnboardingReference{Name: onboarding},
			InvitationRef: crmv1alpha1.OnboardingInvitationReference{Name: invitation},
		},
	}
}

// withInvoice gives a submission invoice details.
func withInvoice(s *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingSubmission {
	s.Spec.Billing = &crmv1alpha1.OnboardingBillingDetails{Invoice: &crmv1alpha1.OnboardingInvoiceDetails{PurchaseOrderNumber: "PO-1"}}
	return s
}

// submissionRecords is records plus an onboarding billed by invoice, with an
// invitation.
func submissionRecords(t *testing.T) client.Reader {
	t.Helper()
	invoiced := onboarding("invoiced-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInvited)
	invoiced.Spec.Billing.PaymentArrangement = crmv1alpha1.PaymentArrangementInvoice
	return fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(recordObjects()...).WithObjects(
		invoiced, invitation("invoiced-onboarding", "jane"),
	).Build()
}

func TestValidateOnboardingSubmissionCreate(t *testing.T) {
	ctx := context.Background()
	c := submissionRecords(t)

	tests := []struct {
		name       string
		submission *crmv1alpha1.OnboardingSubmission
		want       []string
	}{
		{name: "named after an existing invitation of its onboarding", submission: submission("acme-onboarding", "acme-onboarding-jane")},
		{name: "not named after its invitation", submission: func() *crmv1alpha1.OnboardingSubmission {
			s := submission("acme-onboarding", "acme-onboarding-jane")
			s.Name = "another-name"
			return s
		}(), want: []string{`metadata.name: Invalid value: "another-name": must be the invitation's name, "acme-onboarding-jane"`}},
		{name: "missing invitation", submission: submission("acme-onboarding", "nothing"),
			want: []string{`spec.invitationRef.name: Invalid value: "nothing": OnboardingInvitation not found`}},
		{name: "invitation for another onboarding", submission: submission("globex-onboarding", "acme-onboarding-jane"),
			want: []string{`OnboardingInvitation is for onboarding "acme-onboarding", not "globex-onboarding"`}},
		{name: "missing onboarding", submission: submission("nothing", "acme-onboarding-jane"),
			want: []string{`spec.onboardingRef.name: Invalid value: "nothing": OrganizationOnboarding not found`}},
		{name: "owned by something other than its invitation", submission: func() *crmv1alpha1.OnboardingSubmission {
			s := submission("acme-onboarding", "acme-onboarding-jane")
			s.OwnerReferences = []metav1.OwnerReference{ownerRef("OrganizationOnboarding", "acme-onboarding")}
			return s
		}(), want: []string{"can only be owned by its OnboardingInvitation acme-onboarding-jane"}},
		{name: "invoice details on an onboarding billed by invoice", submission: withInvoice(submission("invoiced-onboarding", "invoiced-onboarding-jane"))},
		{name: "invoice details on an onboarding billed by card", submission: withInvoice(submission("acme-onboarding", "acme-onboarding-jane")),
			want: []string{"spec.billing.invoice: Forbidden: invoice details can only be set when the payment arrangement is Invoice"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErrors(t, ValidateOnboardingSubmissionCreate(ctx, c, tt.submission), tt.want...)
		})
	}
}

// customerRecords is records where each onboarding's invitation is in a
// different state, for checking the customer's writes: acme's and
// invoiced's current invitations are redeemed; sent's isn't redeemed yet;
// revoked's was revoked by staff; and replaced's redeemed invitation was
// superseded by a newer one.
func customerRecords(t *testing.T) client.Reader {
	t.Helper()
	current := func(o *crmv1alpha1.OrganizationOnboarding, invitation string) *crmv1alpha1.OrganizationOnboarding {
		o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: invitation}
		return o
	}
	inPhase := func(i *crmv1alpha1.OnboardingInvitation, phase crmv1alpha1.InvitationPhase) *crmv1alpha1.OnboardingInvitation {
		i.Status.Phase = phase
		return i
	}
	invoiced := onboarding("invoiced-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInProgress)
	invoiced.Spec.Billing.PaymentArrangement = crmv1alpha1.PaymentArrangementInvoice
	revoked := inPhase(invitation("revoked-onboarding", "jane"), crmv1alpha1.InvitationPhaseRedeemed)
	revoked.Spec.Revoked = true

	objs := []client.Object{
		current(onboarding("acme-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInProgress), "acme-onboarding-jane"),
		inPhase(invitation("acme-onboarding", "jane"), crmv1alpha1.InvitationPhaseRedeemed),
		current(invoiced, "invoiced-onboarding-jane"),
		inPhase(invitation("invoiced-onboarding", "jane"), crmv1alpha1.InvitationPhaseRedeemed),
		current(onboarding("sent-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInvited), "sent-onboarding-jane"),
		inPhase(invitation("sent-onboarding", "jane"), crmv1alpha1.InvitationPhaseSent),
		current(onboarding("revoked-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInProgress), "revoked-onboarding-jane"),
		revoked,
		current(onboarding("replaced-onboarding", "acme", "acme-sale", crmv1alpha1.OnboardingPhaseInvited), "replaced-onboarding-bob"),
		inPhase(invitation("replaced-onboarding", "jane"), crmv1alpha1.InvitationPhaseRedeemed),
	}
	for _, o := range recordObjects() {
		if o.GetName() != "acme-onboarding" && o.GetName() != "acme-onboarding-jane" {
			objs = append(objs, o)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(objs...).Build()
}

// complete gives a submission the details it needs to be submitted.
func complete(s *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingSubmission {
	s.Spec.OrganizationDetails = &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme Corp"}
	s.Spec.Billing = &crmv1alpha1.OnboardingBillingDetails{
		ContactInfo: &crmv1alpha1.OnboardingBillingContactInfo{Name: "Jane Smith", Email: "billing@acme.example"},
	}
	return s
}

// submitted marks a submission as submitted.
func submitted(s *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingSubmission {
	s.Spec.Submitted = true
	return s
}

func TestValidateOnboardingSubmissionUpdate(t *testing.T) {
	ctx := context.Background()
	c := customerRecords(t)
	withDetails := func(s *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingSubmission {
		s.Spec.OrganizationDetails = &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme Corp"}
		return s
	}

	tests := []struct {
		name    string
		old     *crmv1alpha1.OnboardingSubmission
		updated *crmv1alpha1.OnboardingSubmission
		want    []string
	}{
		{name: "details saved", old: submission("acme-onboarding", "acme-onboarding-jane"),
			updated: withDetails(submission("acme-onboarding", "acme-onboarding-jane"))},
		{name: "invoice details added when billed by invoice", old: submission("invoiced-onboarding", "invoiced-onboarding-jane"),
			updated: withInvoice(submission("invoiced-onboarding", "invoiced-onboarding-jane"))},
		{name: "invoice details added when billed by card", old: submission("acme-onboarding", "acme-onboarding-jane"),
			updated: withInvoice(submission("acme-onboarding", "acme-onboarding-jane")),
			want:    []string{"spec.billing.invoice: Forbidden"}},
		{name: "unchanged invoice details aren't checked again", old: withInvoice(submission("acme-onboarding", "acme-onboarding-jane")),
			updated: withInvoice(submission("acme-onboarding", "acme-onboarding-jane"))},
		{name: "owner removed", old: submission("acme-onboarding", "acme-onboarding-jane"), updated: func() *crmv1alpha1.OnboardingSubmission {
			s := submission("acme-onboarding", "acme-onboarding-jane")
			s.OwnerReferences = nil
			return s
		}(), want: []string{"owner references can't be changed"}},

		// Only the current, redeemed invitation's submission can be changed.
		{name: "details saved before the invitation is redeemed", old: submission("sent-onboarding", "sent-onboarding-jane"),
			updated: withDetails(submission("sent-onboarding", "sent-onboarding-jane")),
			want:    []string{"spec.invitationRef.name: Forbidden: the invitation is Sent, not Redeemed"}},
		{name: "details saved after staff revoked the invitation", old: submission("revoked-onboarding", "revoked-onboarding-jane"),
			updated: withDetails(submission("revoked-onboarding", "revoked-onboarding-jane")),
			want:    []string{"spec.invitationRef.name: Forbidden: the invitation is Revoked, not Redeemed"}},
		{name: "details saved after the invitation was replaced", old: submission("replaced-onboarding", "replaced-onboarding-jane"),
			updated: withDetails(submission("replaced-onboarding", "replaced-onboarding-jane")),
			want:    []string{"spec.invitationRef.name: Forbidden: the invitation is no longer the onboarding's current one"}},
		{name: "status written by CRM before the invitation is redeemed", old: submission("sent-onboarding", "sent-onboarding-jane"),
			updated: func() *crmv1alpha1.OnboardingSubmission {
				s := submission("sent-onboarding", "sent-onboarding-jane")
				s.Status.Terms = &crmv1alpha1.OnboardingSubmissionTerms{CompanyRef: crmv1alpha1.CompanyReference{Name: "acme"}}
				return s
			}()},

		// Submitting needs the required details.
		{name: "submitted with the required details", old: complete(submission("acme-onboarding", "acme-onboarding-jane")),
			updated: submitted(complete(submission("acme-onboarding", "acme-onboarding-jane")))},
		{name: "submitted without any details", old: submission("acme-onboarding", "acme-onboarding-jane"),
			updated: submitted(submission("acme-onboarding", "acme-onboarding-jane")),
			want: []string{
				"spec.organizationDetails.displayName: Required value: required to submit",
				"spec.billing.contactInfo.name: Required value: required to submit",
				"spec.billing.contactInfo.email: Required value: required to submit",
			}},
		{name: "submitted with a blank display name", old: complete(submission("acme-onboarding", "acme-onboarding-jane")),
			updated: func() *crmv1alpha1.OnboardingSubmission {
				s := submitted(complete(submission("acme-onboarding", "acme-onboarding-jane")))
				s.Spec.OrganizationDetails.DisplayName = "  "
				return s
			}(),
			want: []string{"spec.organizationDetails.displayName: Required value"}},
		// Milo and Billing refuse an address without a country.
		{name: "submitted with addresses without a country", old: complete(submission("acme-onboarding", "acme-onboarding-jane")),
			updated: func() *crmv1alpha1.OnboardingSubmission {
				s := submitted(complete(submission("acme-onboarding", "acme-onboarding-jane")))
				s.Spec.OrganizationDetails.ContactInfo = &crmv1alpha1.OnboardingContactInfo{Address: &crmv1alpha1.PostalAddress{City: "Springfield"}}
				s.Spec.Billing.ContactInfo.Address = &crmv1alpha1.PostalAddress{Line1: "1 Main St"}
				return s
			}(),
			want: []string{
				"spec.billing.contactInfo.address.country: Required value: required to submit when an address is given",
				"spec.organizationDetails.contactInfo.address.country: Required value: required to submit when an address is given",
			}},
		{name: "submitted with addresses and their country", old: complete(submission("acme-onboarding", "acme-onboarding-jane")),
			updated: func() *crmv1alpha1.OnboardingSubmission {
				s := submitted(complete(submission("acme-onboarding", "acme-onboarding-jane")))
				s.Spec.OrganizationDetails.ContactInfo = &crmv1alpha1.OnboardingContactInfo{Address: &crmv1alpha1.PostalAddress{Country: "US"}}
				s.Spec.Billing.ContactInfo.Address = &crmv1alpha1.PostalAddress{Country: "GB"}
				return s
			}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErrors(t, ValidateOnboardingSubmissionUpdate(ctx, c, tt.old, tt.updated), tt.want...)
		})
	}
}

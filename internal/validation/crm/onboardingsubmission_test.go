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

func TestValidateOnboardingSubmissionUpdate(t *testing.T) {
	ctx := context.Background()
	c := submissionRecords(t)

	tests := []struct {
		name    string
		old     *crmv1alpha1.OnboardingSubmission
		updated *crmv1alpha1.OnboardingSubmission
		want    []string
	}{
		{name: "details saved", old: submission("acme-onboarding", "acme-onboarding-jane"), updated: func() *crmv1alpha1.OnboardingSubmission {
			s := submission("acme-onboarding", "acme-onboarding-jane")
			s.Spec.OrganizationDetails = &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme Corp"}
			return s
		}()},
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErrors(t, ValidateOnboardingSubmissionUpdate(ctx, c, tt.old, tt.updated), tt.want...)
		})
	}
}

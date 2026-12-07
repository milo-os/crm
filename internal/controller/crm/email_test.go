// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func listEmails(t *testing.T, c client.Client) []notificationv1alpha1.Email {
	t.Helper()
	list := &notificationv1alpha1.EmailList{}
	if err := c.List(context.Background(), list, client.InNamespace(emailNamespace)); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func variable(email notificationv1alpha1.Email, name string) string {
	for _, v := range email.Spec.Variables {
		if v.Name == name {
			return v.Value
		}
	}
	return ""
}

func TestSendingEmailsTheRecipientOnce(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{Name: "jane"}, Spec: crmv1alpha1.PersonSpec{GivenName: "Jane", Email: "jane@acme.example"}}
	alice := &iamv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: staffUser}, Spec: iamv1alpha1.UserSpec{Email: "alice@datum.example", GivenName: "Alice", FamilyName: "Smith"}}
	r, c := reconciler(t, o, i, jane, alice)

	reconcileOnboarding(t, r, o.Name)
	// Retrying the send, as after a failed status write, must not email again.
	sent := getInvitation(t, c, i.Name)
	sent.Status.Phase = ""
	if err := c.Status().Update(context.Background(), sent); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, o.Name)

	emails := listEmails(t, c)
	if len(emails) != 1 {
		t.Fatalf("expected exactly one Email, got %d", len(emails))
	}
	email := emails[0]
	if email.Name != EmailName(i) || email.Spec.TemplateRef.Name != "emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate" {
		t.Errorf("Email = %s with template %s", email.Name, email.Spec.TemplateRef.Name)
	}
	if email.Spec.Recipient.EmailAddress != "jane@acme.example" {
		t.Errorf("recipient = %+v, want the invitation's recipientEmail", email.Spec.Recipient)
	}
	if email.Annotations[onboardingAnnotation] != o.Name || email.Annotations[invitationAnnotation] != i.Name {
		t.Errorf("annotations = %v", email.Annotations)
	}
	want := map[string]string{
		"RecipientName":           "Jane",
		"OrganizationDisplayName": "Acme",
		"InviterName":             "Alice Smith",
		"OnboardingURL":           "https://cloud.example/onboarding/acme-onboarding-jane",
		"ExpiresAt":               now.Add(ttl).Format("January 2, 2006"),
	}
	for name, value := range want {
		if got := variable(email, name); got != value {
			t.Errorf("variable %s = %q, want %q", name, got, value)
		}
	}
}

func TestEmailFallbacks(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	o.Spec.OrganizationDetails = nil
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	i.Spec.InviterRef = nil
	acme := &crmv1alpha1.Company{ObjectMeta: metav1.ObjectMeta{Name: "acme"}, Spec: crmv1alpha1.CompanySpec{DisplayName: "Acme Inc."}}
	r, c := reconciler(t, o, i, acme)

	reconcileOnboarding(t, r, o.Name)

	email := listEmails(t, c)[0]
	for name, value := range map[string]string{
		"RecipientName":           "jane@acme.example",
		"OrganizationDisplayName": "Acme Inc.",
		"InviterName":             "Datum",
	} {
		if got := variable(email, name); got != value {
			t.Errorf("variable %s = %q, want %q", name, got, value)
		}
	}
}

func TestDeliveryIsMirroredOntoTheInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	email := &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{Name: EmailName(i), Namespace: emailNamespace},
		Status: notificationv1alpha1.EmailStatus{Conditions: []metav1.Condition{{
			Type: ConditionDelivered, Status: metav1.ConditionTrue, Reason: "Delivered", Message: "Delivered by the provider.",
			LastTransitionTime: metav1.NewTime(now),
		}}},
	}
	r, c := reconciler(t, o, i, email)

	reconcileOnboarding(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionDelivered)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != "Delivered" {
		t.Errorf("Delivered condition = %+v", cond)
	}
}

func TestBouncedEmailIsMirroredOntoTheInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	email := &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{Name: EmailName(i), Namespace: emailNamespace},
		Status: notificationv1alpha1.EmailStatus{Conditions: []metav1.Condition{{
			Type: ConditionDelivered, Status: metav1.ConditionFalse, Reason: notificationv1alpha1.EmailDeliveryFailedReason,
			Message: "Updated Email status from webhook event: email.bounced", LastTransitionTime: metav1.NewTime(now),
		}}},
	}
	r, c := reconciler(t, o, i, email)

	reconcileOnboarding(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionDelivered)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != notificationv1alpha1.EmailDeliveryFailedReason {
		t.Errorf("Delivered condition = %+v, want False DeliveryFailed", cond)
	}
	// A bounce doesn't end the invitation: it still works until it expires.
	if got.Status.Phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("phase = %q, want Sent", got.Status.Phase)
	}
}

// TestLongNamesAreSentAndTracked checks an onboarding and invitation whose
// names are longer than a label value may be (63 characters): the Email
// keeps them in annotations, which have no such limit, and its delivery
// still reaches the invitation.
func TestLongNamesAreSentAndTracked(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("a", 70)
	o := onboarding(long+"-onboarding", "")
	i := invitation(long+"-onboarding-"+long+"-jane", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	emails := listEmails(t, c)
	if len(emails) != 1 {
		t.Fatalf("expected exactly one Email, got %d", len(emails))
	}
	email := emails[0]
	for key, value := range email.Labels {
		if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
			t.Errorf("label %s would be rejected by the API server: %v", key, errs)
		}
	}
	if email.Annotations[onboardingAnnotation] != o.Name || email.Annotations[invitationAnnotation] != i.Name {
		t.Errorf("annotations = %v, want the full names", email.Annotations)
	}

	// A change to the Email reconciles its onboarding.
	requests := onboardingOfAnnotation(ctx, &email)
	if len(requests) != 1 || requests[0].Name != o.Name {
		t.Fatalf("the Email maps to %v, want onboarding %s", requests, o.Name)
	}

	// Its delivery reaches the invitation.
	apimeta.SetStatusCondition(&email.Status.Conditions, metav1.Condition{
		Type: notificationv1alpha1.EmailDeliveredCondition, Status: metav1.ConditionTrue,
		Reason: notificationv1alpha1.EmailDeliveredReason, Message: "Updated Email status from webhook event: email.delivered",
	})
	// The test client has no status subresource for Emails; a plain update
	// writes the status.
	if err := c.Update(ctx, &email); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, requests[0].Name)

	cond := apimeta.FindStatusCondition(getInvitation(t, c, i.Name).Status.Conditions, ConditionDelivered)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("Delivered condition = %+v, want True", cond)
	}
}

func TestOtherEmailsMapToNothing(t *testing.T) {
	other := &notificationv1alpha1.Email{ObjectMeta: metav1.ObjectMeta{Name: "welcome", Namespace: emailNamespace}}
	if requests := onboardingOfAnnotation(context.Background(), other); len(requests) != 0 {
		t.Errorf("an Email CRM didn't send maps to %v", requests)
	}
}

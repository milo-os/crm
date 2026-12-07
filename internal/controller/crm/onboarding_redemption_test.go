// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// user is a Milo User with an email, verified or not.
func user(name, email string, verified bool) *iamv1alpha1.User {
	state := iamv1alpha1.EmailVerificationStateUnverified
	if verified {
		state = iamv1alpha1.EmailVerificationStateVerified
	}
	return &iamv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")},
		Spec:       iamv1alpha1.UserSpec{Email: email},
		Status:     iamv1alpha1.UserStatus{EmailVerification: state},
	}
}

// sentTo is an onboarding whose current invitation, to jane@acme.example, was
// sent, with its submission and Person.
func sentTo(t *testing.T, objs ...client.Object) (*OnboardingReconciler, client.Client, *crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: i.Name}
	s := submissionOf(i)
	s.UID = types.UID(i.Name + "-submission-uid")
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{Name: "jane"}}
	r, c := reconciler(t, append([]client.Object{o, i, s, jane}, objs...)...)
	return r, c, o, i
}

func TestRedeemingWithTheOneVerifiedUser(t *testing.T) {
	// Emails are matched ignoring case.
	r, c, o, i := sentTo(t, user("jane-user", "Jane@Acme.Example", true))

	reconcileOnboarding(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	if got.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed || got.Status.RedeemedUserRef == nil || got.Status.RedeemedUserRef.Name != "jane-user" {
		t.Fatalf("invitation status = %+v, want Redeemed by jane-user", got.Status)
	}
	if got.Status.RedeemedTime == nil || !got.Status.RedeemedTime.Time.Equal(now) {
		t.Errorf("redeemedTime = %v, want %v", got.Status.RedeemedTime, now)
	}

	person := &crmv1alpha1.Person{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, person); err != nil {
		t.Fatal(err)
	}
	if person.Status.UserRef == nil || person.Status.UserRef.Name != "jane-user" {
		t.Errorf("Person userRef = %+v, want jane-user", person.Status.UserRef)
	}

	binding, err := getBinding(c, i)
	if err != nil {
		t.Fatalf("expected the customer's binding: %v", err)
	}
	if binding.Spec.RoleRef != (iamv1alpha1.RoleReference{Name: customerRole, Namespace: accessNamespace}) {
		t.Errorf("roleRef = %+v", binding.Spec.RoleRef)
	}
	if len(binding.Spec.Subjects) != 1 || binding.Spec.Subjects[0] != (iamv1alpha1.Subject{Kind: "User", Name: "jane-user", UID: "jane-user-uid"}) {
		t.Errorf("subjects = %+v, want the redeemer", binding.Spec.Subjects)
	}
	ref := binding.Spec.ResourceSelector.ResourceRef
	if ref == nil || *ref != (iamv1alpha1.ResourceReference{APIGroup: "crm.miloapis.com", Kind: "OnboardingSubmission",
		Name: i.Name, UID: i.Name + "-submission-uid"}) {
		t.Errorf("resourceRef = %+v, want the invitation's submission only", ref)
	}
	if len(binding.Labels) != 0 || len(binding.Annotations) != 0 {
		t.Errorf("the binding carries metadata: labels %v, annotations %v", binding.Labels, binding.Annotations)
	}

	if phase := getOnboarding(t, c, o.Name).Status.Phase; phase != crmv1alpha1.OnboardingPhaseInProgress {
		t.Errorf("onboarding phase = %q, want InProgress", phase)
	}

	// A second pass changes nothing.
	reconcileOnboarding(t, r, o.Name)
	if again := getInvitation(t, c, i.Name); !again.Status.RedeemedTime.Time.Equal(now) {
		t.Errorf("a second pass redeemed again: %v", again.Status.RedeemedTime)
	}
}

func TestNoRedemptionWithoutAVerifiedUser(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", false))

	reconcileOnboarding(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("phase = %q, want Sent until the User verifies their email", phase)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding, got %v", err)
	}
}

func TestNoRedemptionWhenSeveralVerifiedUsersMatch(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true), user("jane-again", "JANE@acme.example", true))

	reconcileOnboarding(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	if got.Status.Phase != crmv1alpha1.InvitationPhaseSent || got.Status.RedeemedUserRef != nil {
		t.Errorf("invitation status = %+v, want Sent with no redeemer", got.Status)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, crmv1alpha1.ConditionRedeemed)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != crmv1alpha1.ReasonMultipleUsersMatch {
		t.Errorf("Redeemed condition = %+v, want False MultipleUsersMatch", cond)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding, got %v", err)
	}
}

func TestOnlyTheCurrentInvitationIsRedeemed(t *testing.T) {
	t.Run("another invitation is newer", func(t *testing.T) {
		newer := invitation("acme-onboarding-bob", "acme-onboarding", crmv1alpha1.InvitationPhaseSent, time.Second)
		newer.Spec.RecipientEmail = "bob@acme.example"
		newer.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
		r, c, o, i := sentTo(t, newer, user("jane-user", "jane@acme.example", true))

		reconcileOnboarding(t, r, o.Name)

		got := getInvitation(t, c, i.Name)
		if got.Status.Phase != crmv1alpha1.InvitationPhaseRevoked || got.Status.RedeemedUserRef != nil {
			t.Errorf("older invitation = %+v, want Revoked with no redeemer", got.Status)
		}
	})
	t.Run("the onboarding was submitted", func(t *testing.T) {
		r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
		current := getOnboarding(t, c, o.Name)
		current.Status.Phase = crmv1alpha1.OnboardingPhaseCompleting
		if err := c.Status().Update(context.Background(), current); err != nil {
			t.Fatal(err)
		}

		reconcileOnboarding(t, r, o.Name)

		if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseSent {
			t.Errorf("phase = %q, want Sent", phase)
		}
	})
}

func TestAPersonLinkedToAnotherUserKeepsTheLink(t *testing.T) {
	r, c, o, _ := sentTo(t, user("jane-user", "jane@acme.example", true))
	jane := &crmv1alpha1.Person{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, jane); err != nil {
		t.Fatal(err)
	}
	jane.Status.UserRef = &crmv1alpha1.UserReference{Name: "earlier-user"}
	if err := c.Status().Update(context.Background(), jane); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, jane); err != nil {
		t.Fatal(err)
	}
	if jane.Status.UserRef.Name != "earlier-user" {
		t.Errorf("Person userRef = %s, want the earlier link kept", jane.Status.UserRef.Name)
	}
}

func TestUsersMapToTheOnboardingsInvitingThem(t *testing.T) {
	_, c, _, _ := sentTo(t)
	other := invitation("globex-onboarding-jane", "globex-onboarding", crmv1alpha1.InvitationPhaseSent, time.Minute)
	resend := invitation("acme-onboarding-jane-2", "acme-onboarding", "", time.Second)
	for _, i := range []*crmv1alpha1.OnboardingInvitation{other, resend} {
		i.ResourceVersion = ""
		if err := c.Create(context.Background(), i); err != nil {
			t.Fatal(err)
		}
	}

	requests := onboardingsOfUser(c)(context.Background(), user("jane-user", "JANE@acme.example", true))

	got := map[string]int{}
	for _, req := range requests {
		got[req.Name]++
	}
	if len(got) != 2 || got["acme-onboarding"] != 1 || got["globex-onboarding"] != 1 {
		t.Errorf("requests = %v, want each inviting onboarding once", requests)
	}
	if none := onboardingsOfUser(c)(context.Background(), user("bob-user", "bob@acme.example", true)); len(none) != 0 {
		t.Errorf("a User nobody invited maps to %v", none)
	}
}

// TestNoRedemptionAfterTheDeadline is a User verifying their email after the
// invitation's deadline: it expires instead of being redeemed and grants no
// access.
func TestNoRedemptionAfterTheDeadline(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
	late := getInvitation(t, c, i.Name)
	late.Status.ExpiresAt = ptrTime(now.Add(-time.Minute))
	if err := c.Status().Update(context.Background(), late); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	if got.Status.Phase != crmv1alpha1.InvitationPhaseExpired || got.Status.RedeemedUserRef != nil {
		t.Fatalf("invitation status = %+v, want Expired with no redeemer", got.Status)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("an invitation past its deadline was granted access: %v", err)
	}
}

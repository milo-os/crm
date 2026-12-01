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
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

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
func sentTo(t *testing.T, objs ...client.Object) (*RedemptionReconciler, client.Client, *crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: i.Name}
	s := submissionOf(i)
	s.UID = types.UID(i.Name + "-submission-uid")
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{Name: "jane"}}
	r, c := reconciler(t, append([]client.Object{o, i, s, jane}, objs...)...)
	return &RedemptionReconciler{OnboardingReconciler: r}, c, o, i
}

func reconcileRedemption(t *testing.T, r *RedemptionReconciler, onboarding string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: onboarding}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

// reconcileBoth runs a redemption pass, then an onboarding pass, as the
// manager would: the redemption controller marks the invitation redeemed, and
// the onboarding controller links the Person and grants access.
func reconcileBoth(t *testing.T, r *RedemptionReconciler, onboarding string) {
	t.Helper()
	reconcileRedemption(t, r, onboarding)
	reconcileOnboarding(t, r.OnboardingReconciler, onboarding)
}

func getBinding(c client.Client, i *crmv1alpha1.OnboardingInvitation) (*iamv1alpha1.PolicyBinding, error) {
	binding := &iamv1alpha1.PolicyBinding{}
	err := c.Get(context.Background(), types.NamespacedName{Name: BindingName(i), Namespace: accessNamespace}, binding)
	return binding, err
}

func TestRedeemingWithTheOneVerifiedUser(t *testing.T) {
	// Emails are matched ignoring case.
	r, c, o, i := sentTo(t, user("jane-user", "Jane@Acme.Example", true))

	reconcileBoth(t, r, o.Name)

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
	reconcileBoth(t, r, o.Name)
	if again := getInvitation(t, c, i.Name); !again.Status.RedeemedTime.Time.Equal(now) {
		t.Errorf("a second pass redeemed again: %v", again.Status.RedeemedTime)
	}
}

func TestNoRedemptionWithoutAVerifiedUser(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", false))

	reconcileRedemption(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("phase = %q, want Sent until the User verifies their email", phase)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding, got %v", err)
	}
}

func TestNoRedemptionWhenSeveralVerifiedUsersMatch(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true), user("jane-again", "JANE@acme.example", true))

	reconcileRedemption(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	if got.Status.Phase != crmv1alpha1.InvitationPhaseSent || got.Status.RedeemedUserRef != nil {
		t.Errorf("invitation status = %+v, want Sent with no redeemer", got.Status)
	}
	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionRedeemed)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != ReasonMultipleUsersMatch {
		t.Errorf("Redeemed condition = %+v, want False MultipleUsersMatch", cond)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding, got %v", err)
	}
}

func TestOnlyTheCurrentInvitationIsRedeemed(t *testing.T) {
	for name, change := range map[string]func(*crmv1alpha1.OrganizationOnboarding){
		"another invitation is current": func(o *crmv1alpha1.OrganizationOnboarding) {
			o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: "acme-onboarding-bob"}
		},
		"the onboarding was submitted": func(o *crmv1alpha1.OrganizationOnboarding) {
			o.Status.Phase = crmv1alpha1.OnboardingPhaseCompleting
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
			current := getOnboarding(t, c, o.Name)
			change(current)
			if err := c.Status().Update(context.Background(), current); err != nil {
				t.Fatal(err)
			}

			reconcileRedemption(t, r, o.Name)

			if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseSent {
				t.Errorf("phase = %q, want Sent", phase)
			}
		})
	}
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

	reconcileBoth(t, r, o.Name)

	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, jane); err != nil {
		t.Fatal(err)
	}
	if jane.Status.UserRef.Name != "earlier-user" {
		t.Errorf("Person userRef = %s, want the earlier link kept", jane.Status.UserRef.Name)
	}
}

func TestNoAccessWhenTheRedeemerNoLongerMatches(t *testing.T) {
	// Redeemed earlier; the User has since changed their email.
	r, c, o, i := sentTo(t, user("jane-user", "jane@elsewhere.example", true))
	redeemed := getInvitation(t, c, i.Name)
	redeemed.Status.Phase = crmv1alpha1.InvitationPhaseRedeemed
	redeemed.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	if err := c.Status().Update(context.Background(), redeemed); err != nil {
		t.Fatal(err)
	}

	reconcileBoth(t, r, o.Name)

	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding for a User without the recipient email, got %v", err)
	}
}

func TestUsersMapToTheOnboardingsInvitingThem(t *testing.T) {
	r, c, _, _ := sentTo(t)
	other := invitation("globex-onboarding-jane", "globex-onboarding", crmv1alpha1.InvitationPhaseSent, time.Minute)
	resend := invitation("acme-onboarding-jane-2", "acme-onboarding", "", time.Second)
	for _, i := range []*crmv1alpha1.OnboardingInvitation{other, resend} {
		i.ResourceVersion = ""
		if err := c.Create(context.Background(), i); err != nil {
			t.Fatal(err)
		}
	}

	requests := r.onboardingsOfUser(context.Background(), user("jane-user", "JANE@acme.example", true))

	got := map[string]int{}
	for _, req := range requests {
		got[req.Name]++
	}
	if len(got) != 2 || got["acme-onboarding"] != 1 || got["globex-onboarding"] != 1 {
		t.Errorf("requests = %v, want each inviting onboarding once", requests)
	}
	if none := r.onboardingsOfUser(context.Background(), user("bob-user", "bob@acme.example", true)); len(none) != 0 {
		t.Errorf("a User nobody invited maps to %v", none)
	}
}

// redeemedTo is an onboarding in progress whose current invitation was
// redeemed by jane-user, with its submission.
func redeemedTo(t *testing.T, submitted bool) (*OnboardingReconciler, client.Client, *crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	s := submissionOf(i)
	s.Spec.Submitted = submitted
	r, c := reconciler(t, o, i, s, binding(i))
	return r, c, o, i
}

func TestSubmittingRecordsTheSubmission(t *testing.T) {
	r, c, o, i := redeemedTo(t, true)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Errorf("phase = %q, want Completing", got.Status.Phase)
	}
	record := got.Status.Submission
	if record == nil || record.SubmissionRef.Name != i.Name || record.SubmittedBy.Name != "jane-user" || !record.Time.Time.Equal(now) {
		t.Errorf("status.submission = %+v, want %s by jane-user at %v", record, i.Name, now)
	}
}

func TestAnUnsubmittedSubmissionIsNotRecorded(t *testing.T) {
	r, c, o, _ := redeemedTo(t, false)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Submission != nil || got.Status.Phase != crmv1alpha1.OnboardingPhaseInProgress {
		t.Errorf("onboarding status = %+v, want InProgress with no submission recorded", got.Status)
	}
}

// TestRedemptionOnlyMarksTheInvitation checks the redemption controller
// leaves the binding, the Person, and the onboarding to the onboarding
// controller, so only one controller creates and deletes bindings.
func TestRedemptionOnlyMarksTheInvitation(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))

	reconcileRedemption(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Fatalf("phase = %q, want Redeemed", phase)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("the redemption controller created a binding: %v", err)
	}
	if phase := getOnboarding(t, c, o.Name).Status.Phase; phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("onboarding phase = %q, want Invited until the onboarding controller's pass", phase)
	}
}

// TestASupersededInvitationKeepsNoBinding is the race seen end to end: a
// redemption pass running after a resend must not grant the superseded
// invitation access again.
func TestASupersededInvitationKeepsNoBinding(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
	reconcileBoth(t, r, o.Name)
	if _, err := getBinding(c, i); err != nil {
		t.Fatalf("expected the first invitation's binding: %v", err)
	}

	// Staff resend: the newer invitation supersedes the first.
	resend := invitation("acme-onboarding-jane-2", o.Name, "", time.Second)
	resend.ResourceVersion = ""
	if err := c.Create(context.Background(), resend); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r.OnboardingReconciler, o.Name)
	assertRevoked(t, getInvitation(t, c, i.Name), ReasonSuperseded)
	assertBindingGone(t, c, i)

	// Later passes of both controllers never bring it back.
	reconcileBoth(t, r, o.Name)
	reconcileBoth(t, r, o.Name)
	assertBindingGone(t, c, i)
	if _, err := getBinding(c, resend); err != nil {
		t.Errorf("expected the new invitation's binding: %v", err)
	}
}

// TestNoRedemptionAfterTheDeadline is a User verifying their email after the
// invitation's deadline, while it is still marked Sent because the onboarding
// controller hasn't expired it yet: it must not be redeemed, and then expires.
func TestNoRedemptionAfterTheDeadline(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
	late := getInvitation(t, c, i.Name)
	late.Status.ExpiresAt = ptrTime(now.Add(-time.Minute))
	if err := c.Status().Update(context.Background(), late); err != nil {
		t.Fatal(err)
	}

	reconcileRedemption(t, r, o.Name)

	got := getInvitation(t, c, i.Name)
	if got.Status.Phase != crmv1alpha1.InvitationPhaseSent || got.Status.RedeemedUserRef != nil {
		t.Fatalf("invitation status = %+v, want Sent with no redeemer: it is past its deadline", got.Status)
	}

	reconcileBoth(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseExpired {
		t.Errorf("phase = %q, want Expired", phase)
	}
	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("an invitation past its deadline was granted access: %v", err)
	}
}

// TestAReplacementDoesNotDiscardASubmission is staff replacing the recipient
// after the customer submitted, before CRM took the submission as final:
// the submission is kept and recorded, and the replacement is revoked.
func TestAReplacementDoesNotDiscardASubmission(t *testing.T) {
	r, c, o, i := redeemedTo(t, true)
	replacement := invitation("acme-onboarding-bob", o.Name, "", time.Second)
	replacement.Spec.PersonRef = crmv1alpha1.PersonReference{Name: "bob"}
	replacement.ResourceVersion = ""
	if err := c.Create(context.Background(), replacement); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("the submitted invitation's phase = %q, want Redeemed", phase)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: i.Name}, &crmv1alpha1.OnboardingSubmission{}); err != nil {
		t.Errorf("the submitted submission was discarded: %v", err)
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("the submitter lost access: %v", err)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Errorf("onboarding phase = %q, want Completing", got.Status.Phase)
	}
	if got.Status.Submission == nil || got.Status.Submission.SubmissionRef.Name != i.Name {
		t.Errorf("status.submission = %+v, want %s", got.Status.Submission, i.Name)
	}
	if got.Status.CurrentInvitationRef == nil || got.Status.CurrentInvitationRef.Name != i.Name {
		t.Errorf("currentInvitationRef = %+v, want the submitted invitation", got.Status.CurrentInvitationRef)
	}
	assertRevoked(t, getInvitation(t, c, replacement.Name), ReasonOnboardingSubmitted)
	if err := c.Get(context.Background(), types.NamespacedName{Name: replacement.Name}, &crmv1alpha1.OnboardingSubmission{}); !apierrors.IsNotFound(err) {
		t.Errorf("the replacement was sent: its submission exists (%v)", err)
	}
}

// TestASubmitDuringAReplacementIsKept is the customer's submit landing while
// CRM supersedes their invitation: after CRM checked the submission, still a
// draft, but before it deleted it. The delete is conditional on the version
// CRM checked, so it is refused; the next pass sees the submit, keeps the
// submission, and revokes the replacement instead.
func TestASubmitDuringAReplacementIsKept(t *testing.T) {
	ctx := context.Background()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	replacement := invitation("acme-onboarding-bob", o.Name, "", time.Second)
	replacement.Spec.PersonRef = crmv1alpha1.PersonReference{Name: "bob"}

	submitted := false
	r, c := reconcilerWith(t, interceptor.Funcs{
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*crmv1alpha1.OnboardingSubmission); ok && obj.GetName() == i.Name && !submitted {
				// The customer's submit is acknowledged just before CRM deletes.
				submitted = true
				draft := &crmv1alpha1.OnboardingSubmission{}
				if err := cl.Get(ctx, types.NamespacedName{Name: i.Name}, draft); err != nil {
					return err
				}
				draft.Spec.Submitted = true
				if err := cl.Update(ctx, draft); err != nil {
					return err
				}
			}
			return cl.Delete(ctx, obj, opts...)
		},
	}, o, i, replacement, submissionOf(i), binding(i))

	// The first pass supersedes the draft's invitation, but its delete is
	// refused: the submission changed since CRM checked it.
	if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}}); !apierrors.IsConflict(err) {
		t.Fatalf("first pass: err = %v, want a conflict on the changed submission", err)
	}
	if !submitted {
		t.Fatal("the test's submit never happened")
	}
	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("after the refused delete, phase = %q, want Redeemed: nothing is ended", phase)
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("after the refused delete, the customer lost access: %v", err)
	}

	// The next pass sees the submit and keeps it.
	reconcileOnboarding(t, r, o.Name)

	kept := getSubmission(t, c, i.Name)
	if !kept.Spec.Submitted {
		t.Errorf("the submission = %+v, want the customer's submit", kept.Spec)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting ||
		got.Status.Submission == nil || got.Status.Submission.SubmissionRef.Name != i.Name {
		t.Errorf("onboarding status = %+v, want Completing with %s recorded", got.Status, i.Name)
	}
	assertRevoked(t, getInvitation(t, c, replacement.Name), ReasonOnboardingSubmitted)
}

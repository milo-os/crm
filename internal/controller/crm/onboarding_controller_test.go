// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

const (
	ttl             = 7 * 24 * time.Hour
	accessNamespace = "milo-system"
	emailNamespace  = "milo-system"
	staffUser       = "340583683847097153"
	customerRole    = "crm.miloapis.com-onboarding-customer"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{crmv1alpha1.AddToScheme, iamv1alpha1.AddToScheme, notificationv1alpha1.AddToScheme,
		resourcemanagerv1alpha1.AddToScheme, billingv1alpha1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// reconciler runs against a fake API server holding objs.
func reconciler(t *testing.T, objs ...client.Object) (*OnboardingReconciler, client.Client) {
	t.Helper()
	return reconcilerWith(t, interceptor.Funcs{}, objs...)
}

// reconcilerWith is reconciler with funcs intercepting the fake API server's
// calls, to make something happen at an exact moment of a reconcile.
func reconcilerWith(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) (*OnboardingReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithInterceptorFuncs(funcs).
		WithObjects(objs...).
		WithStatusSubresource(&crmv1alpha1.OrganizationOnboarding{}, &crmv1alpha1.OnboardingInvitation{},
			&crmv1alpha1.OnboardingSubmission{}, &crmv1alpha1.Person{}).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, onboardingRefField, func(obj client.Object) []string {
			return []string{obj.(*crmv1alpha1.OnboardingInvitation).Spec.OnboardingRef.Name}
		}).
		// The email indexes redemption registers on the manager.
		WithIndex(&iamv1alpha1.User{}, userEmailIndex, func(obj client.Object) []string {
			return []string{emailKey(obj.(*iamv1alpha1.User).Spec.Email)}
		}).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, invitationRecipientIndex, func(obj client.Object) []string {
			return []string{emailKey(obj.(*crmv1alpha1.OnboardingInvitation).Spec.RecipientEmail)}
		}).
		Build()
	return &OnboardingReconciler{Client: c, APIReader: c, InvitationTTL: ttl, AccessNamespace: accessNamespace, CustomerRole: customerRole,
		EmailNamespace: emailNamespace, InvitationEmailTemplate: "emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate", OnboardingURL: "https://cloud.example/onboarding/",
		now: func() time.Time { return now }}, c
}

func onboarding(name string, phase crmv1alpha1.OnboardingPhase) *crmv1alpha1.OrganizationOnboarding {
	return &crmv1alpha1.OrganizationOnboarding{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")},
		Spec: crmv1alpha1.OrganizationOnboardingSpec{
			CompanyRef:          crmv1alpha1.CompanyReference{Name: "acme"},
			OpportunityRef:      crmv1alpha1.OpportunityReference{Name: "acme-sale"},
			OrganizationDetails: &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme"},
			Billing: crmv1alpha1.OnboardingBilling{OnboardingBillingTerms: crmv1alpha1.OnboardingBillingTerms{
				Currency:           crmv1alpha1.BillingCurrencyUSD,
				PaymentArrangement: crmv1alpha1.PaymentArrangementCard,
			}},
		},
		Status: crmv1alpha1.OrganizationOnboardingStatus{Phase: phase},
	}
}

// invitation is an invitation to onboarding, created age before now.
func invitation(name, onboarding string, phase crmv1alpha1.InvitationPhase, age time.Duration) *crmv1alpha1.OnboardingInvitation {
	return &crmv1alpha1.OnboardingInvitation{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid"), CreationTimestamp: metav1.NewTime(now.Add(-age))},
		Spec: crmv1alpha1.OnboardingInvitationSpec{
			OnboardingRef:  crmv1alpha1.OrganizationOnboardingReference{Name: onboarding},
			PersonRef:      crmv1alpha1.PersonReference{Name: "jane"},
			RecipientEmail: "jane@acme.example",
			InviterRef:     &crmv1alpha1.UserReference{Name: staffUser},
		},
		Status: crmv1alpha1.OnboardingInvitationStatus{Phase: phase},
	}
}

// binding is the customer's PolicyBinding for an invitation.
func binding(invitation *crmv1alpha1.OnboardingInvitation) *iamv1alpha1.PolicyBinding {
	return &iamv1alpha1.PolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: BindingName(invitation), Namespace: accessNamespace}}
}

func reconcileOnboarding(t *testing.T, r *OnboardingReconciler, name string) reconcile.Result {
	t.Helper()
	result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return result
}

func getOnboarding(t *testing.T, c client.Client, name string) *crmv1alpha1.OrganizationOnboarding {
	t.Helper()
	o := &crmv1alpha1.OrganizationOnboarding{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, o); err != nil {
		t.Fatal(err)
	}
	return o
}

func getInvitation(t *testing.T, c client.Client, name string) *crmv1alpha1.OnboardingInvitation {
	t.Helper()
	i := &crmv1alpha1.OnboardingInvitation{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, i); err != nil {
		t.Fatal(err)
	}
	return i
}

func getSubmission(t *testing.T, c client.Client, name string) *crmv1alpha1.OnboardingSubmission {
	t.Helper()
	s := &crmv1alpha1.OnboardingSubmission{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, s); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertRevoked(t *testing.T, i *crmv1alpha1.OnboardingInvitation, reason string) {
	t.Helper()
	if i.Status.Phase != crmv1alpha1.InvitationPhaseRevoked {
		t.Errorf("invitation %s phase = %q, want Revoked", i.Name, i.Status.Phase)
	}
	cond := apimeta.FindStatusCondition(i.Status.Conditions, ConditionRevoked)
	if cond == nil || cond.Reason != reason {
		t.Errorf("invitation %s Revoked condition = %+v, want reason %s", i.Name, cond, reason)
	}
}

// submissionOf is an invitation's submission, as CRM created it.
func submissionOf(i *crmv1alpha1.OnboardingInvitation) *crmv1alpha1.OnboardingSubmission {
	return &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: i.Name},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef: i.Spec.OnboardingRef,
			InvitationRef: crmv1alpha1.OnboardingInvitationReference{Name: i.Name},
		},
	}
}

func assertSubmissionGone(t *testing.T, c client.Client, i *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Name: i.Name}, &crmv1alpha1.OnboardingSubmission{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected the submission of %s to be deleted, got %v", i.Name, err)
	}
}

func assertBindingGone(t *testing.T, c client.Client, i *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Name: BindingName(i), Namespace: accessNamespace}, &iamv1alpha1.PolicyBinding{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected the binding of %s to be deleted, got %v", i.Name, err)
	}
}

func TestSendingAnInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	result := reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("onboarding phase = %q, want Invited", got.Status.Phase)
	}
	if got.Status.CurrentInvitationRef == nil || got.Status.CurrentInvitationRef.Name != i.Name {
		t.Errorf("currentInvitationRef = %+v, want %s", got.Status.CurrentInvitationRef, i.Name)
	}
	if got.Status.InvoiceAuthorization != nil {
		t.Errorf("a card onboarding shouldn't record an invoice authorization, got %+v", got.Status.InvoiceAuthorization)
	}

	sent := getInvitation(t, c, i.Name)
	if sent.Status.Phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("invitation phase = %q, want Sent", sent.Status.Phase)
	}
	if sent.Status.SentTime == nil || !sent.Status.SentTime.Time.Equal(now) {
		t.Errorf("sentTime = %v, want %v", sent.Status.SentTime, now)
	}
	if sent.Status.ExpiresAt == nil || !sent.Status.ExpiresAt.Time.Equal(now.Add(ttl)) {
		t.Errorf("expiresAt = %v, want %v", sent.Status.ExpiresAt, now.Add(ttl))
	}
	if result.RequeueAfter != ttl+time.Second {
		t.Errorf("RequeueAfter = %v, want the time to expiry", result.RequeueAfter)
	}

	submission := getSubmission(t, c, i.Name)
	if submission.Spec.OnboardingRef.Name != o.Name || submission.Spec.InvitationRef.Name != i.Name {
		t.Errorf("submission references = %+v", submission.Spec)
	}
	if submission.Spec.OrganizationDetails == nil || submission.Spec.OrganizationDetails.DisplayName != "Acme" {
		t.Errorf("submission wasn't seeded from the onboarding: %+v", submission.Spec.OrganizationDetails)
	}
	terms := submission.Status.Terms
	if terms == nil || terms.CompanyRef.Name != "acme" || terms.Billing.Currency != crmv1alpha1.BillingCurrencyUSD ||
		terms.Billing.PaymentArrangement != crmv1alpha1.PaymentArrangementCard || terms.InvoiceAuthorization != nil {
		t.Errorf("submission status.terms = %+v, want the onboarding's", terms)
	}
	if len(submission.OwnerReferences) != 1 || submission.OwnerReferences[0].Name != i.Name {
		t.Errorf("submission owner = %+v, want the invitation", submission.OwnerReferences)
	}

	// A second pass changes nothing.
	reconcileOnboarding(t, r, o.Name)
	again := getInvitation(t, c, i.Name)
	if !again.Status.SentTime.Time.Equal(now) {
		t.Errorf("a second pass resent the invitation: %v", again.Status.SentTime)
	}
}

func TestInvoiceAuthorizationIsTheSender(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	o.Spec.Billing.PaymentArrangement = crmv1alpha1.PaymentArrangementInvoice
	o.Spec.Billing.AgreementReference = "MSA-7"
	o.Spec.Billing.Invoice = &crmv1alpha1.OnboardingInvoiceDetails{PurchaseOrderNumber: "PO-1"}
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	auth := getOnboarding(t, c, o.Name).Status.InvoiceAuthorization
	if auth == nil || auth.UserRef.Name != staffUser || !auth.Time.Time.Equal(now) {
		t.Errorf("invoiceAuthorization = %+v, want the inviter at send time", auth)
	}
	submission := getSubmission(t, c, i.Name)
	if submission.Spec.Billing == nil || submission.Spec.Billing.Invoice == nil || submission.Spec.Billing.Invoice.PurchaseOrderNumber != "PO-1" {
		t.Errorf("submission invoice details weren't seeded: %+v", submission.Spec.Billing)
	}
	terms := submission.Status.Terms
	if terms == nil || terms.Billing.PaymentArrangement != crmv1alpha1.PaymentArrangementInvoice || terms.Billing.AgreementReference != "MSA-7" {
		t.Fatalf("submission status.terms = %+v, want the onboarding's", terms)
	}
	// The terms are recorded after the onboarding records the authorization,
	// so they carry the same one.
	if got := terms.InvoiceAuthorization; got == nil || got.UserRef.Name != staffUser || !got.Time.Time.Equal(now) {
		t.Errorf("status.terms.invoiceAuthorization = %+v, want the onboarding's", got)
	}
}

func TestNewerInvitationSupersedesOlder(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	older := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	newer := invitation("acme-onboarding-bob", o.Name, "", time.Minute)
	corrected := submissionOf(older)
	corrected.Spec.OrganizationDetails = &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme Corrected"}
	r, c := reconciler(t, o, older, newer, corrected, binding(older))

	reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, older.Name), ReasonSuperseded)
	assertBindingGone(t, c, older)
	assertSubmissionGone(t, c, older)
	if getInvitation(t, c, newer.Name).Status.Phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("the newer invitation wasn't sent")
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.CurrentInvitationRef.Name != newer.Name {
		t.Errorf("currentInvitationRef = %s, want %s", got.Status.CurrentInvitationRef.Name, newer.Name)
	}
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("a replaced recipient should put the onboarding back to Invited, got %q", got.Status.Phase)
	}
	seeded := getSubmission(t, c, newer.Name)
	// The new submission starts again from the onboarding; the older one's
	// corrections are gone with it.
	if seeded.Spec.OrganizationDetails == nil || seeded.Spec.OrganizationDetails.DisplayName != "Acme" {
		t.Errorf("the new submission wasn't seeded from the onboarding: %+v", seeded.Spec.OrganizationDetails)
	}
	if seeded.Status.Terms == nil || seeded.Status.Terms.CompanyRef != o.Spec.CompanyRef || seeded.Status.Terms.Billing.Currency != crmv1alpha1.BillingCurrencyUSD {
		t.Errorf("the new submission's terms aren't the onboarding's: %+v", seeded.Status.Terms)
	}
}

func TestSameSecondInvitationsAreOrderedByName(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	a := invitation("acme-onboarding-a", o.Name, "", time.Minute)
	b := invitation("acme-onboarding-b", o.Name, "", time.Minute)
	r, c := reconciler(t, o, a, b)

	reconcileOnboarding(t, r, o.Name)

	if getOnboarding(t, c, o.Name).Status.CurrentInvitationRef.Name != b.Name {
		t.Errorf("expected %s to be current", b.Name)
	}
	assertRevoked(t, getInvitation(t, c, a.Name), ReasonSuperseded)
}

func TestStaffRevokingAnInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Spec.Revoked = true
	r, c := reconciler(t, o, i, submissionOf(i), binding(i))

	reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, i.Name), ReasonRevokedByStaff)
	assertBindingGone(t, c, i)
	assertSubmissionGone(t, c, i)
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
}

func TestInvitationExpires(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, 8*24*time.Hour)
	i.Status.ExpiresAt = ptrTime(now.Add(-time.Hour))
	r, c := reconciler(t, o, i, submissionOf(i))

	reconcileOnboarding(t, r, o.Name)

	expired := getInvitation(t, c, i.Name)
	if expired.Status.Phase != crmv1alpha1.InvitationPhaseExpired {
		t.Errorf("phase = %q, want Expired", expired.Status.Phase)
	}
	if cond := apimeta.FindStatusCondition(expired.Status.Conditions, ConditionExpired); cond == nil || cond.Reason != ReasonNotRedeemedInTime {
		t.Errorf("Expired condition = %+v", cond)
	}
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
	assertSubmissionGone(t, c, i)
}

func TestRedeemedInvitationDoesNotExpire(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, 8*24*time.Hour)
	i.Status.ExpiresAt = ptrTime(now.Add(-time.Hour))
	r, c := reconciler(t, o, i)

	result := reconcileOnboarding(t, r, o.Name)

	if getInvitation(t, c, i.Name).Status.Phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("a redeemed invitation expired")
	}
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want none for a redeemed invitation", result.RequeueAfter)
	}
}

func TestCancellingAnOnboarding(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	o.Spec.Cancelled = true
	o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: "acme-onboarding-jane"}
	redeemed := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	expired := invitation("acme-onboarding-old", o.Name, crmv1alpha1.InvitationPhaseExpired, 10*24*time.Hour)
	r, c := reconciler(t, o, redeemed, expired, submissionOf(redeemed), binding(redeemed))

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled || got.Status.CurrentInvitationRef != nil {
		t.Errorf("onboarding status = %+v, want Cancelled with no current invitation", got.Status)
	}
	assertRevoked(t, getInvitation(t, c, redeemed.Name), ReasonOnboardingCancelled)
	assertBindingGone(t, c, redeemed)
	assertSubmissionGone(t, c, redeemed)
	if getInvitation(t, c, expired.Name).Status.Phase != crmv1alpha1.InvitationPhaseExpired {
		t.Errorf("an expired invitation should stay Expired")
	}
}

func TestSubmittedOnboardingIsLeftAlone(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseCompleting)
	i := invitation("acme-onboarding-bob", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	if getInvitation(t, c, i.Name).Status.Phase != "" {
		t.Errorf("an invitation to a submitted onboarding was sent")
	}
}

func TestStaffRevokingAnUnredeemedInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	i.Spec.Revoked = true
	r, c := reconciler(t, o, i, submissionOf(i))

	result := reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, i.Name), ReasonRevokedByStaff)
	assertSubmissionGone(t, c, i)
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want none: a revoked invitation doesn't expire", result.RequeueAfter)
	}
}

func TestCancellingAnOnboardingBeforeRedemption(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	o.Spec.Cancelled = true
	sent := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	sent.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	r, c := reconciler(t, o, sent, submissionOf(sent))

	reconcileOnboarding(t, r, o.Name)

	if got := getOnboarding(t, c, o.Name); got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled {
		t.Errorf("phase = %q, want Cancelled", got.Status.Phase)
	}
	assertRevoked(t, getInvitation(t, c, sent.Name), ReasonOnboardingCancelled)
	assertSubmissionGone(t, c, sent)
}

func TestCancellingADraftOnboarding(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	o.Spec.Cancelled = true
	r, c := reconciler(t, o)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled || got.Status.CurrentInvitationRef != nil {
		t.Errorf("onboarding status = %+v, want Cancelled with no current invitation", got.Status)
	}
}

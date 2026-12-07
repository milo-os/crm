// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

const (
	submitter = "jane-user"
	salesUser = "sam-user"
)

// completing is a submitted Card onboarding with everything completion
// reads: the submitted invitation and the customer's binding, the
// Opportunity and its owner, and the submitter, whose PlatformAccess is in
// access (none when empty).
func completing(access iamv1alpha1.PlatformAccessState) (*crmv1alpha1.OrganizationOnboarding, []client.Object) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	i := invitation(s.Spec.InvitationRef.Name, o.Name, crmv1alpha1.InvitationPhaseRedeemed, 0)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: submitter}
	opportunity := &crmv1alpha1.Opportunity{
		ObjectMeta: metav1.ObjectMeta{Name: o.Spec.OpportunityRef.Name},
		Spec:       crmv1alpha1.OpportunitySpec{OwnerRef: crmv1alpha1.UserReference{Name: salesUser}},
	}
	objs := []client.Object{o, s, company, i, binding(i), opportunity,
		&iamv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: salesUser}, Spec: iamv1alpha1.UserSpec{GivenName: "Sam", FamilyName: "Rivera", Email: "sam@datum.example"}},
		&iamv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: submitter}, Spec: iamv1alpha1.UserSpec{GivenName: "Jane", FamilyName: "Smith", Email: "jane@acme.example"}},
	}
	if access != "" {
		objs = append(objs, platformAccess(submitter, access))
	}
	return o, objs
}

func platformAccess(user string, state iamv1alpha1.PlatformAccessState) *iamv1alpha1.PlatformAccess {
	return &iamv1alpha1.PlatformAccess{
		ObjectMeta: metav1.ObjectMeta{Name: user},
		Spec:       iamv1alpha1.PlatformAccessSpec{UserRef: iamv1alpha1.UserReference{Name: user}, State: state},
	}
}

func membershipKey(o *crmv1alpha1.OrganizationOnboarding) types.NamespacedName {
	return types.NamespacedName{Namespace: "organization-" + OrganizationName(o), Name: MembershipName(submitter)}
}

// billingIsReady reports the billing account Ready with a payment method.
func billingIsReady(t *testing.T, c client.Client, o *crmv1alpha1.OrganizationOnboarding) {
	t.Helper()
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Phase = billingv1alpha1.BillingAccountPhaseReady
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionTrue, "PaymentMethodReady")}
	})
}

func completionEmail(t *testing.T, c client.Client, o *crmv1alpha1.OrganizationOnboarding) *notificationv1alpha1.Email {
	t.Helper()
	email := &notificationv1alpha1.Email{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: emailNamespace, Name: CompletionEmailName(o)}, email); err != nil {
		t.Fatalf("completion Email: %v", err)
	}
	return email
}

func TestCompletingAnOnboarding(t *testing.T) {
	o, objs := completing(iamv1alpha1.PlatformAccessStateApproved)
	r, c := reconcilerWith(t, interceptor.Funcs{}, objs...)

	reconcileOnboarding(t, r, o.Name)

	// The submitter is made the organization's owner, as soon as it exists.
	membership := &resourcemanagerv1alpha1.OrganizationMembership{}
	if err := c.Get(context.Background(), membershipKey(o), membership); err != nil {
		t.Fatalf("membership: %v", err)
	}
	if membership.Spec.UserRef.Name != submitter || membership.Spec.OrganizationRef.Name != OrganizationName(o) ||
		len(membership.Spec.Roles) != 1 || membership.Spec.Roles[0].Name != ownerRole || membership.Spec.Roles[0].Namespace != ownerRoleNamespace {
		t.Errorf("membership spec = %+v, want the submitter as owner of the organization", membership.Spec)
	}
	if membership.Labels[onboardingUIDLabel] != string(o.UID) || membership.Annotations[onboardingAnnotation] != o.Name {
		t.Errorf("membership provenance = %v, %v", membership.Labels, membership.Annotations)
	}
	got := getOnboarding(t, c, o.Name)
	assertCondition(t, got, crmv1alpha1.ConditionAdministratorReady, metav1.ConditionTrue, crmv1alpha1.ReasonReady)
	assertCondition(t, got, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting || got.Status.CompletionTime != nil {
		t.Fatalf("completed before billing was ready: phase %s", got.Status.Phase)
	}

	billingIsReady(t, c, o)
	reconcileOnboarding(t, r, o.Name)

	got = getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseComplete || got.Status.CompletionTime == nil || !got.Status.CompletionTime.Time.Equal(now) {
		t.Fatalf("phase = %s, completionTime = %v; want Complete at %v", got.Status.Phase, got.Status.CompletionTime, now)
	}
	i := &crmv1alpha1.OnboardingInvitation{ObjectMeta: metav1.ObjectMeta{Name: o.Name + "-jane", UID: types.UID(o.Name + "-jane-uid")}}
	assertBindingGone(t, c, i)

	// Once Complete, CRM emails the Opportunity owner.
	reconcileOnboarding(t, r, o.Name)
	email := completionEmail(t, c, o)
	if email.Spec.Recipient.UserRef.Name != salesUser || email.Spec.TemplateRef.Name != "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate" {
		t.Errorf("email recipient = %+v, template = %s", email.Spec.Recipient, email.Spec.TemplateRef.Name)
	}
	want := map[string]string{"RecipientName": "Sam", "CompanyName": "Acme", "OrganizationDisplayName": "Acme", "SubmitterName": "Jane Smith",
		"OrganizationURL": "https://staff.datum.net/customers/organizations/" + OrganizationName(o)}
	for _, v := range email.Spec.Variables {
		if want[v.Name] != v.Value {
			t.Errorf("variable %s = %q, want %q", v.Name, v.Value, want[v.Name])
		}
		delete(want, v.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing variables %v", want)
	}
	assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionOwnerNotified, metav1.ConditionUnknown, crmv1alpha1.ReasonSending)

	// Delivery is mirrored, and nothing is sent again.
	email.Status.Conditions = []metav1.Condition{{Type: crmv1alpha1.ConditionDelivered, Status: metav1.ConditionTrue, Reason: "Delivered", Message: "sent", LastTransitionTime: metav1.NewTime(now)}}
	if err := c.Status().Update(context.Background(), email); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, o.Name)
	reconcileOnboarding(t, r, o.Name)
	assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionOwnerNotified, metav1.ConditionTrue, "Delivered")
	emails := &notificationv1alpha1.EmailList{}
	if err := c.List(context.Background(), emails); err != nil {
		t.Fatal(err)
	}
	if len(emails.Items) != 1 {
		t.Errorf("%d emails, want 1", len(emails.Items))
	}
}

func TestCompletionWaitsForPlatformAccess(t *testing.T) {
	o, objs := completing("")
	r, c := reconcilerWith(t, interceptor.Funcs{}, objs...)
	reconcileOnboarding(t, r, o.Name)
	billingIsReady(t, c, o)

	// The fraud system hasn't created the submitter's PlatformAccess yet.
	reconcileOnboarding(t, r, o.Name)
	got := getOnboarding(t, c, o.Name)
	assertCondition(t, got, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonWaitingForPlatformAccess)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Fatalf("phase = %s without platform access, want Completing", got.Status.Phase)
	}

	// It creates it Pending; CRM approves it and completes the onboarding.
	access := platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending)
	if err := c.Create(context.Background(), access); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, o.Name)
	got = getOnboarding(t, c, o.Name)
	assertCondition(t, got, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseComplete {
		t.Errorf("phase = %s, want Complete", got.Status.Phase)
	}
	if pa := getPlatformAccess(t, c, submitter); pa.Spec.State != iamv1alpha1.PlatformAccessStateApproved {
		t.Errorf("PlatformAccess = %s, want Approved", pa.Spec.State)
	}
}

// TestADeniedSubmitterKeepsTheOnboardingWaiting is the fraud system
// rejecting or suspending the submitter while the onboarding is Completing:
// it stays Completing, pending review, until the platform approves them.
func TestADeniedSubmitterKeepsTheOnboardingWaiting(t *testing.T) {
	for _, state := range []iamv1alpha1.PlatformAccessState{iamv1alpha1.PlatformAccessStateRejected, iamv1alpha1.PlatformAccessStateSuspended} {
		t.Run(string(state), func(t *testing.T) {
			o, objs := completing(state)
			r, c := reconcilerWith(t, interceptor.Funcs{}, objs...)
			reconcileOnboarding(t, r, o.Name)
			billingIsReady(t, c, o)

			for range 3 {
				reconcileOnboarding(t, r, o.Name)
				got := getOnboarding(t, c, o.Name)
				assertCondition(t, got, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonPlatformAccessDenied)
				if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting || got.Status.CompletionTime != nil {
					t.Fatalf("phase = %s with %s platform access, want Completing", got.Status.Phase, state)
				}
			}

			// Someone on the platform side approves them; the onboarding
			// completes on its own.
			access := &iamv1alpha1.PlatformAccess{}
			if err := c.Get(context.Background(), types.NamespacedName{Name: submitter}, access); err != nil {
				t.Fatal(err)
			}
			access.Spec.State = iamv1alpha1.PlatformAccessStateApproved
			if err := c.Update(context.Background(), access); err != nil {
				t.Fatal(err)
			}
			reconcileOnboarding(t, r, o.Name)
			if got := getOnboarding(t, c, o.Name); got.Status.Phase != crmv1alpha1.OnboardingPhaseComplete {
				t.Errorf("phase = %s once approved, want Complete", got.Status.Phase)
			}
		})
	}
}

func TestAnExistingMembershipGetsTheOwnerRole(t *testing.T) {
	o, objs := completing(iamv1alpha1.PlatformAccessStateApproved)
	viewer := resourcemanagerv1alpha1.RoleReference{Name: "viewer", Namespace: "milo-system"}
	existing := &resourcemanagerv1alpha1.OrganizationMembership{
		ObjectMeta: metav1.ObjectMeta{Name: membershipKey(o).Name, Namespace: membershipKey(o).Namespace},
		Spec: resourcemanagerv1alpha1.OrganizationMembershipSpec{
			OrganizationRef: resourcemanagerv1alpha1.OrganizationReference{Name: OrganizationName(o)},
			UserRef:         resourcemanagerv1alpha1.MemberReference{Name: submitter},
			Roles:           []resourcemanagerv1alpha1.RoleReference{viewer},
		},
	}
	r, c := reconcilerWith(t, interceptor.Funcs{}, append(objs, existing)...)

	reconcileOnboarding(t, r, o.Name)

	membership := &resourcemanagerv1alpha1.OrganizationMembership{}
	if err := c.Get(context.Background(), membershipKey(o), membership); err != nil {
		t.Fatal(err)
	}
	if !hasRole(membership.Spec.Roles, viewer) || !hasRole(membership.Spec.Roles, resourcemanagerv1alpha1.RoleReference{Name: ownerRole, Namespace: ownerRoleNamespace}) {
		t.Errorf("roles = %+v, want the existing role and the owner role", membership.Spec.Roles)
	}
}

func TestAFailedEmailDoesNotReverseCompletion(t *testing.T) {
	o, objs := completing(iamv1alpha1.PlatformAccessStateApproved)
	o.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
	o.Status.CompletionTime = &metav1.Time{Time: now}
	o.Status.OrganizationRef = &crmv1alpha1.OrganizationReference{Name: OrganizationName(o)}
	refused := errors.New("notification service unavailable")
	r, c := reconcilerWith(t, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*notificationv1alpha1.Email); ok {
				return refused
			}
			return c.Create(ctx, obj, opts...)
		},
	}, objs...)

	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}})

	if !errors.Is(err, refused) || errors.Is(err, reconcile.TerminalError(nil)) {
		t.Errorf("err = %v, want the refusal, retried", err)
	}
	if got := getOnboarding(t, c, o.Name); got.Status.Phase != crmv1alpha1.OnboardingPhaseComplete || got.Status.CompletionTime == nil {
		t.Errorf("phase = %s, completionTime = %v; completion must stand", got.Status.Phase, got.Status.CompletionTime)
	}
}

func TestAnUndeliveredEmailIsReported(t *testing.T) {
	o, objs := completing(iamv1alpha1.PlatformAccessStateApproved)
	o.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
	o.Status.CompletionTime = &metav1.Time{Time: now}
	o.Status.OrganizationRef = &crmv1alpha1.OrganizationReference{Name: OrganizationName(o)}
	email := &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{Name: CompletionEmailName(o), Namespace: emailNamespace},
		Status: notificationv1alpha1.EmailStatus{Conditions: []metav1.Condition{{
			Type: crmv1alpha1.ConditionDelivered, Status: metav1.ConditionFalse, Reason: "DeliveryFailed", Message: "bounced", LastTransitionTime: metav1.NewTime(now),
		}}},
	}
	r, c := reconcilerWith(t, interceptor.Funcs{}, append(objs, email)...)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	assertCondition(t, got, crmv1alpha1.ConditionOwnerNotified, metav1.ConditionFalse, "DeliveryFailed")
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseComplete {
		t.Errorf("phase = %s, want Complete", got.Status.Phase)
	}
}

func TestNoOwnerToNotify(t *testing.T) {
	o, objs := completing(iamv1alpha1.PlatformAccessStateApproved)
	o.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
	o.Status.CompletionTime = &metav1.Time{Time: now}
	o.Status.OrganizationRef = &crmv1alpha1.OrganizationReference{Name: OrganizationName(o)}
	var kept []client.Object
	for _, obj := range objs {
		if _, ok := obj.(*crmv1alpha1.Opportunity); !ok {
			kept = append(kept, obj)
		}
	}
	r, c := reconcilerWith(t, interceptor.Funcs{}, kept...)

	reconcileOnboarding(t, r, o.Name)

	assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionOwnerNotified, metav1.ConditionFalse, crmv1alpha1.ReasonOwnerNotFound)
	err := c.Get(context.Background(), types.NamespacedName{Namespace: emailNamespace, Name: CompletionEmailName(o)}, &notificationv1alpha1.Email{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("an Email was created with no owner: %v", err)
	}
}

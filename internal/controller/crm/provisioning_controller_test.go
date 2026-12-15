// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	billingapply "go.miloapis.com/billing/applyconfiguration/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// submitted is an onboarding the customer submitted, with its submission and
// Company. arrangement is the payment arrangement staff chose.
func submitted(arrangement crmv1alpha1.PaymentArrangement) (*crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingSubmission, *crmv1alpha1.Company) {
	o := provisionedOnboarding()
	s := fullSubmission(o)
	if arrangement == crmv1alpha1.PaymentArrangementCard {
		s.Spec.Billing.Invoice = nil
		s.Status.Terms.Billing = crmv1alpha1.OnboardingBillingTerms{Currency: crmv1alpha1.BillingCurrencyUSD, PaymentArrangement: crmv1alpha1.PaymentArrangementCard}
		s.Status.Terms.InvoiceAuthorization = nil
	}
	o.Spec.Billing.PaymentArrangement = arrangement
	o.Status.Submission = &crmv1alpha1.OnboardingSubmissionRecord{
		SubmissionRef: crmv1alpha1.OnboardingSubmissionReference{Name: s.Name},
		SubmittedBy:   crmv1alpha1.UserReference{Name: "jane-user"},
		Time:          metav1.NewTime(now),
	}
	company := &crmv1alpha1.Company{ObjectMeta: metav1.ObjectMeta{Name: "acme"}, Spec: crmv1alpha1.CompanySpec{DisplayName: "Acme"}}
	return o, s, company
}

func provisioner(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) (*ProvisioningReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithInterceptorFuncs(funcs).
		WithObjects(objs...).
		WithStatusSubresource(&crmv1alpha1.OrganizationOnboarding{}, &crmv1alpha1.OnboardingSubmission{},
			&billingv1alpha1.BillingAccount{}, &billingv1alpha1.BillingArrangement{},
			&resourcemanagerv1alpha1.OrganizationMembership{}, &notificationv1alpha1.Email{}).
		// The indexes the PlatformAccessReconciler registers on the manager.
		WithIndex(&iamv1alpha1.PlatformAccess{}, platformAccessUserIndex, func(obj client.Object) []string {
			return []string{obj.(*iamv1alpha1.PlatformAccess).Spec.UserRef.Name}
		}).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, redeemedUserIndex, func(obj client.Object) []string {
			if ref := obj.(*crmv1alpha1.OnboardingInvitation).Status.RedeemedUserRef; ref != nil {
				return []string{ref.Name}
			}
			return nil
		}).
		Build()
	return &ProvisioningReconciler{Client: c, APIReader: c,
		OwnerRole: ownerRole, OwnerRoleNamespace: ownerRoleNamespace, AccessNamespace: accessNamespace,
		EmailNamespace: emailNamespace, CompletionEmailTemplate: "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate",
		StaffPortalURL: "https://staff.datum.net/",
		now:            func() time.Time { return now }}, c
}

const (
	ownerRole          = "owner"
	ownerRoleNamespace = "datum-cloud"
)

func provision(t *testing.T, r *ProvisioningReconciler, name string) reconcile.Result {
	t.Helper()
	result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return result
}

func accountKey(o *crmv1alpha1.OrganizationOnboarding) types.NamespacedName {
	return types.NamespacedName{Namespace: "organization-" + OrganizationName(o), Name: BillingAccountName(o)}
}

// billingReports sets the billing account's status as Billing would.
func billingReports(t *testing.T, c client.Client, o *crmv1alpha1.OrganizationOnboarding, update func(*billingv1alpha1.BillingAccountStatus)) {
	t.Helper()
	account := &billingv1alpha1.BillingAccount{}
	if err := c.Get(context.Background(), accountKey(o), account); err != nil {
		t.Fatal(err)
	}
	update(&account.Status)
	if err := c.Status().Update(context.Background(), account); err != nil {
		t.Fatal(err)
	}
}

func paymentReady(status metav1.ConditionStatus, reason string) metav1.Condition {
	return metav1.Condition{Type: billingv1alpha1.BillingAccountConditionPaymentReady, Status: status, Reason: reason, Message: "from Billing", LastTransitionTime: metav1.NewTime(now)}
}

func assertCondition(t *testing.T, o *crmv1alpha1.OrganizationOnboarding, condition string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	got := apimeta.FindStatusCondition(o.Status.Conditions, condition)
	if got == nil || got.Status != status || got.Reason != reason {
		t.Errorf("%s = %+v, want %s with reason %s", condition, got, status, reason)
	}
}

func TestProvisioningACardOnboarding(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)

	provision(t, r, o.Name)

	org := &resourcemanagerv1alpha1.Organization{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: OrganizationName(o)}, org); err != nil {
		t.Fatalf("organization: %v", err)
	}
	if org.Labels[onboardingUIDLabel] != string(o.UID) || len(org.OwnerReferences) != 0 {
		t.Errorf("organization labels = %v, owners = %v; want the onboarding's UID and no owners", org.Labels, org.OwnerReferences)
	}
	gotCompany := &crmv1alpha1.Company{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "acme"}, gotCompany); err != nil {
		t.Fatal(err)
	}
	if len(gotCompany.Spec.OrganizationRefs) != 1 || gotCompany.Spec.OrganizationRefs[0].Name != org.Name {
		t.Errorf("Company organizationRefs = %+v, want the new organization", gotCompany.Spec.OrganizationRefs)
	}
	account := &billingv1alpha1.BillingAccount{}
	if err := c.Get(context.Background(), accountKey(o), account); err != nil {
		t.Fatalf("billing account: %v", err)
	}
	if err := c.Get(context.Background(), accountKey(o), &billingv1alpha1.BillingArrangement{}); !apierrors.IsNotFound(err) {
		t.Errorf("a Card onboarding got a BillingArrangement: %v", err)
	}

	got := getOnboarding(t, c, o.Name)
	if got.Status.OrganizationRef == nil || got.Status.OrganizationRef.Name != org.Name ||
		got.Status.BillingAccountRef == nil || got.Status.BillingAccountRef.Name != account.Name {
		t.Errorf("status refs = %+v, %+v", got.Status.OrganizationRef, got.Status.BillingAccountRef)
	}
	assertCondition(t, got, ConditionOrganizationReady, metav1.ConditionTrue, ReasonReady)
	assertCondition(t, got, ConditionBillingAccountReady, metav1.ConditionFalse, ReasonAccountProvisioning)
	assertCondition(t, got, ConditionPaymentReady, metav1.ConditionFalse, ReasonWaitingForAccount)
	if apimeta.FindStatusCondition(got.Status.Conditions, ConditionBillingArrangementReady) != nil {
		t.Error("a Card onboarding reports BillingArrangementReady")
	}

	// Billing sets the account up; the customer has no card yet.
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Phase = billingv1alpha1.BillingAccountPhaseReady
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionFalse, "NotConfigured")}
	})
	provision(t, r, o.Name)
	got = getOnboarding(t, c, o.Name)
	assertCondition(t, got, ConditionBillingAccountReady, metav1.ConditionTrue, ReasonReady)
	assertCondition(t, got, ConditionPaymentReady, metav1.ConditionFalse, "NotConfigured")

	// The customer's payment method becomes active.
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionTrue, "PaymentMethodReady")}
	})
	provision(t, r, o.Name)
	assertCondition(t, getOnboarding(t, c, o.Name), ConditionPaymentReady, metav1.ConditionTrue, "PaymentMethodReady")
}

func TestProvisioningAnInvoiceOnboarding(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementInvoice)
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)

	provision(t, r, o.Name)
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Phase = billingv1alpha1.BillingAccountPhaseReady
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionFalse, "ArrangementScheduled")}
	})
	provision(t, r, o.Name)

	arrangement := &billingv1alpha1.BillingArrangement{}
	key := types.NamespacedName{Namespace: accountKey(o).Namespace, Name: BillingArrangementName(o)}
	if err := c.Get(context.Background(), key, arrangement); err != nil {
		t.Fatalf("arrangement: %v", err)
	}
	if arrangement.Spec.ApplicationRef != nil || arrangement.Spec.BillingAccountRef.Name != BillingAccountName(o) {
		t.Errorf("arrangement spec = %+v", arrangement.Spec)
	}
	got := getOnboarding(t, c, o.Name)
	// A scheduled arrangement doesn't count.
	assertCondition(t, got, ConditionBillingArrangementReady, metav1.ConditionFalse, ReasonArrangementNotActive)
	assertCondition(t, got, ConditionPaymentReady, metav1.ConditionFalse, ReasonArrangementNotActive)

	// Billing puts the arrangement in effect, with no payment method.
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{Name: arrangement.Name, Type: billingv1alpha1.BillingArrangementTypeInvoice}
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionTrue, "InvoiceTerms")}
	})
	provision(t, r, o.Name)
	got = getOnboarding(t, c, o.Name)
	for _, condition := range []string{ConditionOrganizationReady, ConditionBillingAccountReady} {
		assertCondition(t, got, condition, metav1.ConditionTrue, ReasonReady)
	}
	assertCondition(t, got, ConditionBillingArrangementReady, metav1.ConditionTrue, ReasonArrangementActive)
	assertCondition(t, got, ConditionPaymentReady, metav1.ConditionTrue, "InvoiceTerms")
}

func TestAnInvoiceOnboardingNeedsItsOwnArrangement(t *testing.T) {
	// A card alone makes Billing report PaymentReady, but it isn't proof
	// invoicing was granted.
	o, s, company := submitted(crmv1alpha1.PaymentArrangementInvoice)
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)
	provision(t, r, o.Name)
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Phase = billingv1alpha1.BillingAccountPhaseReady
		s.Conditions = []metav1.Condition{paymentReady(metav1.ConditionTrue, "PaymentMethodReady")}
	})

	provision(t, r, o.Name)

	assertCondition(t, getOnboarding(t, c, o.Name), ConditionPaymentReady, metav1.ConditionFalse, ReasonArrangementNotActive)
}

func TestProvisioningAgainCreatesNothingNew(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementInvoice)
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)
	provision(t, r, o.Name)
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) { s.Phase = billingv1alpha1.BillingAccountPhaseReady })

	for range 3 {
		provision(t, r, o.Name)
	}

	for _, list := range []client.ObjectList{&resourcemanagerv1alpha1.OrganizationList{}, &billingv1alpha1.BillingAccountList{}, &billingv1alpha1.BillingArrangementList{}} {
		if err := c.List(context.Background(), list); err != nil {
			t.Fatal(err)
		}
		if n := apimeta.LenList(list); n != 1 {
			t.Errorf("%T has %d items, want 1", list, n)
		}
	}
	gotCompany := &crmv1alpha1.Company{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: company.Name}, gotCompany); err != nil {
		t.Fatal(err)
	}
	if len(gotCompany.Spec.OrganizationRefs) != 1 {
		t.Errorf("Company organizationRefs = %+v, want the organization once", gotCompany.Spec.OrganizationRefs)
	}
}

func TestResumingAfterARestartBetweenSteps(t *testing.T) {
	// The organization was created, but CRM stopped before recording it.
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	labels, annotations := provenance(o)
	org := &resourcemanagerv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: OrganizationName(o), Labels: labels, Annotations: annotations}}
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company, org)

	provision(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.OrganizationRef == nil || got.Status.OrganizationRef.Name != org.Name {
		t.Errorf("organizationRef = %+v, want the organization created before the restart", got.Status.OrganizationRef)
	}
	assertCondition(t, got, ConditionOrganizationReady, metav1.ConditionTrue, ReasonReady)
	if err := c.Get(context.Background(), accountKey(o), &billingv1alpha1.BillingAccount{}); err != nil {
		t.Errorf("billing account: %v", err)
	}
}

func TestAnOrganizationNotCreatedByTheOnboardingIsLeftUntouched(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	taken := &resourcemanagerv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{
		Name:   OrganizationName(o),
		Labels: map[string]string{onboardingUIDLabel: "another-onboarding-uid"},
	}}
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company, taken)

	result := provision(t, r, o.Name)

	if result.RequeueAfter != objectExistsRecheck {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, objectExistsRecheck)
	}
	org := &resourcemanagerv1alpha1.Organization{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: taken.Name}, org); err != nil {
		t.Fatal(err)
	}
	if org.Labels[onboardingUIDLabel] != "another-onboarding-uid" || org.Annotations[displayNameAnnotation] != "" {
		t.Errorf("the other onboarding's organization was changed: %+v", org.ObjectMeta)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.OrganizationRef != nil {
		t.Errorf("organizationRef = %+v, want none", got.Status.OrganizationRef)
	}
	assertCondition(t, got, ConditionOrganizationReady, metav1.ConditionFalse, ReasonObjectExists)
	assertCondition(t, got, ConditionBillingAccountReady, metav1.ConditionFalse, ReasonWaitingForOrganization)
	if err := c.Get(context.Background(), accountKey(o), &billingv1alpha1.BillingAccount{}); !apierrors.IsNotFound(err) {
		t.Errorf("billing account created for an organization CRM didn't provision: %v", err)
	}
}

// TestProvisioningOnlyWhileCompleting covers the phases where CRM does
// nothing; a Complete onboarding only notifies its owner, which
// TestCompletingAnOnboarding covers.
func TestProvisioningOnlyWhileCompleting(t *testing.T) {
	for _, phase := range []crmv1alpha1.OnboardingPhase{crmv1alpha1.OnboardingPhaseInProgress, crmv1alpha1.OnboardingPhaseCancelled} {
		t.Run(string(phase), func(t *testing.T) {
			o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
			o.Status.Phase = phase
			r, c := provisioner(t, interceptor.Funcs{}, o, s, company)

			provision(t, r, o.Name)

			if err := c.Get(context.Background(), types.NamespacedName{Name: OrganizationName(o)}, &resourcemanagerv1alpha1.Organization{}); !apierrors.IsNotFound(err) {
				t.Errorf("organization provisioned in phase %s: %v", phase, err)
			}
			if got := getOnboarding(t, c, o.Name); len(got.Status.Conditions) != 0 {
				t.Errorf("conditions = %+v, want none", got.Status.Conditions)
			}
		})
	}
}

func TestInvoiceWithoutAuthorizationIsNeverGranted(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementInvoice)
	s.Status.Terms.InvoiceAuthorization = nil
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)
	provision(t, r, o.Name)
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) { s.Phase = billingv1alpha1.BillingAccountPhaseReady })

	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}})

	if err == nil || errors.Is(err, reconcile.TerminalError(nil)) {
		t.Errorf("err = %v, want an error retried with backoff", err)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: accountKey(o).Namespace, Name: BillingArrangementName(o)}, &billingv1alpha1.BillingArrangement{}); !apierrors.IsNotFound(err) {
		t.Errorf("arrangement created without authorization: %v", err)
	}
	got := getOnboarding(t, c, o.Name)
	assertCondition(t, got, ConditionBillingArrangementReady, metav1.ConditionFalse, ReasonInvoiceNotAuthorized)
	assertCondition(t, got, ConditionPaymentReady, metav1.ConditionFalse, ReasonArrangementNotActive)
}

func TestARefusedWriteIsReported(t *testing.T) {
	cases := map[string]struct {
		err error
	}{
		"invalid": {err: apierrors.NewInvalid(schema.GroupKind{Group: "billing.miloapis.com", Kind: "BillingAccount"}, "x",
			field.ErrorList{field.Required(field.NewPath("spec", "contactInfo", "address", "country"), "")})},
		"unavailable": {err: apierrors.NewServiceUnavailable("try again")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
			r, c := provisioner(t, interceptor.Funcs{
				Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
					if _, ok := obj.(*billingapply.BillingAccountApplyConfiguration); ok {
						return tc.err
					}
					return c.Apply(ctx, obj, opts...)
				},
			}, o, s, company)

			_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}})

			if err == nil || errors.Is(err, reconcile.TerminalError(nil)) {
				t.Errorf("err = %v, want an error retried with backoff", err)
			}
			got := getOnboarding(t, c, o.Name)
			assertCondition(t, got, ConditionOrganizationReady, metav1.ConditionTrue, ReasonReady)
			assertCondition(t, got, ConditionBillingAccountReady, metav1.ConditionFalse, ReasonApplyFailed)
			if got.Status.BillingAccountRef != nil {
				t.Errorf("billingAccountRef = %+v, want none", got.Status.BillingAccountRef)
			}
		})
	}
}

func TestTheBillingAccountIsWrittenInItsOrganization(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	r, c := provisioner(t, interceptor.Funcs{
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if _, ok := obj.(*billingapply.BillingAccountApplyConfiguration); ok {
				return errors.New("the BillingAccount was written from the platform root")
			}
			return c.Apply(ctx, obj, opts...)
		},
	}, o, s, company)
	var organizations []string
	r.OrganizationClient = func(organization string) (client.Client, error) {
		organizations = append(organizations, organization)
		// The root client refuses BillingAccounts; the organization's writes past it.
		return c.(interface{ Unwrap() client.WithWatch }).Unwrap(), nil
	}

	provision(t, r, o.Name)

	if len(organizations) != 1 || organizations[0] != OrganizationName(o) {
		t.Errorf("organization clients = %v, want one for %s", organizations, OrganizationName(o))
	}
	if err := c.Get(context.Background(), accountKey(o), &billingv1alpha1.BillingAccount{}); err != nil {
		t.Fatalf("billing account: %v", err)
	}
	assertCondition(t, getOnboarding(t, c, o.Name), ConditionBillingAccountReady, metav1.ConditionFalse, ReasonAccountProvisioning)
}

func TestAnOrganizationClientThatCannotBeBuiltIsReported(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementCard)
	r, c := provisioner(t, interceptor.Funcs{}, o, s, company)
	r.OrganizationClient = func(string) (client.Client, error) { return nil, errors.New("no client") }

	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}})

	if err == nil || errors.Is(err, reconcile.TerminalError(nil)) {
		t.Errorf("err = %v, want an error retried with backoff", err)
	}
	assertCondition(t, getOnboarding(t, c, o.Name), ConditionBillingAccountReady, metav1.ConditionFalse, ReasonApplyFailed)
}

func TestTheBillingArrangementIsWrittenInItsOrganization(t *testing.T) {
	o, s, company := submitted(crmv1alpha1.PaymentArrangementInvoice)
	r, c := provisioner(t, interceptor.Funcs{
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			switch obj.(type) {
			case *billingapply.BillingAccountApplyConfiguration, *billingapply.BillingArrangementApplyConfiguration:
				return errors.New("a Billing record was written from the platform root")
			}
			return c.Apply(ctx, obj, opts...)
		},
	}, o, s, company)
	var organizations []string
	r.OrganizationClient = func(organization string) (client.Client, error) {
		organizations = append(organizations, organization)
		// The root client refuses Billing records; the organization's writes past it.
		return c.(interface{ Unwrap() client.WithWatch }).Unwrap(), nil
	}
	provision(t, r, o.Name)
	billingReports(t, c, o, func(s *billingv1alpha1.BillingAccountStatus) {
		s.Phase = billingv1alpha1.BillingAccountPhaseReady
	})

	provision(t, r, o.Name)

	key := types.NamespacedName{Namespace: accountKey(o).Namespace, Name: BillingArrangementName(o)}
	if err := c.Get(context.Background(), key, &billingv1alpha1.BillingArrangement{}); err != nil {
		t.Fatalf("billing arrangement: %v", err)
	}
	for _, organization := range organizations {
		if organization != OrganizationName(o) {
			t.Errorf("organization clients = %v, want only %s", organizations, OrganizationName(o))
		}
	}
	assertCondition(t, getOnboarding(t, c, o.Name), ConditionBillingArrangementReady, metav1.ConditionFalse, ReasonArrangementNotActive)
}

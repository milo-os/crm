// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// fullAddress is a postal address with every field set.
func fullAddress(country string) *crmv1alpha1.PostalAddress {
	return &crmv1alpha1.PostalAddress{Country: country, Line1: "1 Main St", Line2: "Suite 2", City: "Springfield", Region: "IL", PostalCode: "62701"}
}

// fullSubmission is a submitted Invoice submission with every field the
// customer and staff can set.
func fullSubmission(onboarding *crmv1alpha1.OrganizationOnboarding) *crmv1alpha1.OnboardingSubmission {
	return &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: onboarding.Name + "-jane"},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef: crmv1alpha1.OrganizationOnboardingReference{Name: onboarding.Name},
			InvitationRef: crmv1alpha1.OnboardingInvitationReference{Name: onboarding.Name + "-jane"},
			OrganizationDetails: &crmv1alpha1.OnboardingOrganizationDetails{
				DisplayName: "Acme",
				ContactInfo: &crmv1alpha1.OnboardingContactInfo{
					Name: "Jane Smith", Email: "jane@acme.example", BusinessName: "Acme Inc.", Address: fullAddress("US"),
				},
			},
			Billing: &crmv1alpha1.OnboardingBillingDetails{
				ContactInfo: &crmv1alpha1.OnboardingBillingContactInfo{
					Name: "Accounts", Email: "billing@acme.example", BusinessName: "Acme Holdings Inc.",
					InvoiceEmails: []string{"invoices@acme.example"}, Address: fullAddress("GB"),
				},
				TaxIDs:  []crmv1alpha1.TaxID{{Type: "gb_vat", Value: "GB123456789"}},
				Invoice: &crmv1alpha1.OnboardingInvoiceDetails{PurchaseOrderNumber: "PO-42", AccountsPayableEmail: "ap@acme.example"},
			},
			Submitted: true,
		},
		Status: crmv1alpha1.OnboardingSubmissionStatus{Terms: &crmv1alpha1.OnboardingSubmissionTerms{
			CompanyRef: crmv1alpha1.CompanyReference{Name: "acme"},
			Billing: crmv1alpha1.OnboardingBillingTerms{
				Currency:           crmv1alpha1.BillingCurrencyUSD,
				PaymentArrangement: crmv1alpha1.PaymentArrangementInvoice,
				AgreementReference: "MSA-2026-001",
			},
			InvoiceAuthorization: &crmv1alpha1.InvoiceAuthorization{
				UserRef: crmv1alpha1.UserReference{Name: staffUser},
				Time:    metav1.NewTime(now),
			},
		}},
	}
}

func provisionedOnboarding() *crmv1alpha1.OrganizationOnboarding {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseCompleting)
	o.UID = types.UID("8f3k2a1b-0000-4000-8000-000000000001")
	return o
}

// decode turns what CRM applies into the target service's Go type, the way
// the API server reads it.
func decode(t *testing.T, applied any, into any) {
	t.Helper()
	data, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatal(err)
	}
}

// assertMapped fails for every field of v that a fully completed submission
// leaves unset, unless it is listed in excluded, and for every excluded field
// that is set. When Milo or Billing add a field to one of these types, this
// fails until CRM maps it or excludes it on purpose.
func assertMapped(t *testing.T, name string, v any, excluded ...string) {
	t.Helper()
	skip := map[string]bool{}
	for _, f := range excluded {
		skip[f] = true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			t.Errorf("%s: not mapped at all", name)
			return
		}
		rv = rv.Elem()
	}
	for i := 0; i < rv.NumField(); i++ {
		field := rv.Type().Field(i)
		jsonName := strings.Split(field.Tag.Get("json"), ",")[0]
		if jsonName == "" || jsonName == "-" {
			continue
		}
		set := !rv.Field(i).IsZero()
		switch {
		case skip[jsonName] && set:
			t.Errorf("%s.%s is excluded from the mapping but set", name, jsonName)
		case !skip[jsonName] && !set:
			t.Errorf("%s.%s isn't mapped from the submission; map it, or exclude it in this test with the reason", name, jsonName)
		}
	}
}

func TestEveryOrganizationFieldIsMapped(t *testing.T) {
	o := provisionedOnboarding()
	applied, err := organizationApply(o, fullSubmission(o))
	if err != nil {
		t.Fatal(err)
	}
	org := &resourcemanagerv1alpha1.Organization{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(applied.Object, org); err != nil {
		t.Fatal(err)
	}

	assertMapped(t, "OrganizationSpec", org.Spec,
		"type",               // deprecated; ignored with unified organizations
		"emailDomainJoining", // the customer turns it on once they own the organization
	)
	assertMapped(t, "OrganizationContactInfo", org.Spec.ContactInfo)
	assertMapped(t, "OrganizationAddress", org.Spec.ContactInfo.Address)
}

func TestEveryBillingAccountFieldIsMapped(t *testing.T) {
	o := provisionedOnboarding()
	account := &billingv1alpha1.BillingAccount{}
	decode(t, billingAccountApply(o, OrganizationName(o), fullSubmission(o)), account)

	assertMapped(t, "BillingAccountSpec", account.Spec,
		"paymentTerms",            // Billing always applies its standard terms
		"defaultPaymentMethodRef", // set by the payment-method flow; CRM stores no payment credentials
		"defaultForNewProjects",   // only matters with more than one billing account
	)
	assertMapped(t, "BillingContactInfo", account.Spec.ContactInfo)
	assertMapped(t, "BillingAddress", account.Spec.ContactInfo.Address)
	assertMapped(t, "TaxID", account.Spec.TaxIDs[0])
}

func TestEveryBillingArrangementFieldIsMapped(t *testing.T) {
	o := provisionedOnboarding()
	arrangement := &billingv1alpha1.BillingArrangement{}
	decode(t, billingArrangementApply(o, OrganizationName(o), fullSubmission(o)), arrangement)

	assertMapped(t, "BillingArrangementSpec", arrangement.Spec,
		"startsAt",         // Billing starts it when it is created
		"endsAt",           // invoicing doesn't end on its own
		"applicationRef",   // a sales-led grant has no customer application
		"endsWithContract", // onboarding grants invoicing on its own, not under a contract
	)
	assertMapped(t, "InvoiceArrangementTerms", arrangement.Spec.Invoice,
		"netDays",     // Billing's standard terms apply; custom terms are out of scope
		"creditLimit", // Billing is removing credit limits; CRM never sets one
	)
}

func TestOrganizationMapping(t *testing.T) {
	o := provisionedOnboarding()
	applied, err := organizationApply(o, fullSubmission(o))
	if err != nil {
		t.Fatal(err)
	}
	org := &resourcemanagerv1alpha1.Organization{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(applied.Object, org); err != nil {
		t.Fatal(err)
	}

	if org.Name != "org-"+string(o.UID) {
		t.Errorf("name = %q, want org-<onboarding uid>", org.Name)
	}
	if got := org.Annotations[displayNameAnnotation]; got != "Acme" {
		t.Errorf("display name = %q, want Acme", got)
	}
	wantLabels := map[string]string{managedByLabel: managedByValue, onboardingUIDLabel: string(o.UID)}
	if !reflect.DeepEqual(org.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", org.Labels, wantLabels)
	}
	if got := org.Annotations[onboardingAnnotation]; got != o.Name {
		t.Errorf("onboarding annotation = %q, want %q", got, o.Name)
	}
	if len(org.OwnerReferences) != 0 {
		t.Errorf("owner references = %v, want none: CRM never owns what it provisions", org.OwnerReferences)
	}
	if _, ok := applied.Object["status"]; ok {
		t.Error("the apply carries status, which belongs to Milo")
	}
	want := &resourcemanagerv1alpha1.OrganizationContactInfo{
		Name: "Jane Smith", Email: "jane@acme.example", BusinessName: "Acme Inc.",
		Address: &resourcemanagerv1alpha1.OrganizationAddress{Country: "US", Line1: "1 Main St", Line2: "Suite 2", City: "Springfield", Region: "IL", PostalCode: "62701"},
	}
	if !reflect.DeepEqual(org.Spec.ContactInfo, want) {
		t.Errorf("contact = %+v, want %+v", org.Spec.ContactInfo, want)
	}
}

func TestOrganizationContactFallsBackToTheBillingContact(t *testing.T) {
	// Milo needs a name and an email on any organization contact; the
	// customer must complete the billing contact's to submit.
	o := provisionedOnboarding()
	s := fullSubmission(o)
	s.Spec.OrganizationDetails.ContactInfo = nil

	applied, err := organizationApply(o, s)
	if err != nil {
		t.Fatal(err)
	}
	org := &resourcemanagerv1alpha1.Organization{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(applied.Object, org); err != nil {
		t.Fatal(err)
	}
	want := &resourcemanagerv1alpha1.OrganizationContactInfo{Name: "Accounts", Email: "billing@acme.example", BusinessName: "Acme Holdings Inc."}
	if !reflect.DeepEqual(org.Spec.ContactInfo, want) {
		t.Errorf("contact = %+v, want %+v", org.Spec.ContactInfo, want)
	}
}

func TestBillingAccountMapping(t *testing.T) {
	o := provisionedOnboarding()
	account := &billingv1alpha1.BillingAccount{}
	decode(t, billingAccountApply(o, OrganizationName(o), fullSubmission(o)), account)

	if account.Name != "onboarding-"+string(o.UID) || account.Namespace != "organization-org-"+string(o.UID) {
		t.Errorf("account = %s/%s, want organization-org-<uid>/onboarding-<uid>", account.Namespace, account.Name)
	}
	if account.Spec.CurrencyCode != "USD" {
		t.Errorf("currency = %q, want the USD staff chose", account.Spec.CurrencyCode)
	}
	want := &billingv1alpha1.BillingContactInfo{
		Name: "Accounts", Email: "billing@acme.example", BusinessName: "Acme Holdings Inc.",
		InvoiceEmails: []string{"invoices@acme.example"},
		Address:       &billingv1alpha1.BillingAddress{Country: "GB", Line1: "1 Main St", Line2: "Suite 2", City: "Springfield", Region: "IL", PostalCode: "62701"},
	}
	if !reflect.DeepEqual(account.Spec.ContactInfo, want) {
		t.Errorf("contact = %+v, want %+v", account.Spec.ContactInfo, want)
	}
	if got := account.Spec.TaxIDs; !reflect.DeepEqual(got, []billingv1alpha1.TaxID{{Type: "gb_vat", Value: "GB123456789"}}) {
		t.Errorf("tax IDs = %+v", got)
	}
	if account.Labels[onboardingUIDLabel] != string(o.UID) || len(account.OwnerReferences) != 0 {
		t.Errorf("labels = %v, owner references = %v; want the onboarding's UID and no owners", account.Labels, account.OwnerReferences)
	}
}

func TestBillingArrangementMapping(t *testing.T) {
	o := provisionedOnboarding()
	arrangement := &billingv1alpha1.BillingArrangement{}
	decode(t, billingArrangementApply(o, OrganizationName(o), fullSubmission(o)), arrangement)

	if arrangement.Spec.Type != billingv1alpha1.BillingArrangementTypeInvoice ||
		arrangement.Spec.BillingAccountRef.Name != BillingAccountName(o) ||
		arrangement.Spec.ApplicationRef != nil {
		t.Errorf("spec = %+v, want an Invoice arrangement for the onboarding's account, without an application", arrangement.Spec)
	}
	want := &billingv1alpha1.InvoiceArrangementTerms{AccountsPayableEmail: "ap@acme.example", PurchaseOrderNumber: "PO-42", AgreementReference: "MSA-2026-001"}
	if !reflect.DeepEqual(arrangement.Spec.Invoice, want) {
		t.Errorf("invoice = %+v, want %+v", arrangement.Spec.Invoice, want)
	}
	wantReason := "Invoice billing granted by CRM onboarding acme-onboarding (8f3k2a1b-0000-4000-8000-000000000001) for Company acme, authorized by User 340583683847097153 at 2026-12-01T10:00:00Z"
	if arrangement.Spec.Reason != wantReason {
		t.Errorf("reason = %q, want %q", arrangement.Spec.Reason, wantReason)
	}
}

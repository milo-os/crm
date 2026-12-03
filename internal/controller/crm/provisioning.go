// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	billingapply "go.miloapis.com/billing/applyconfiguration/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Provenance of what CRM provisions in other services. CRM never owns these
// resources: deleting an onboarding must not delete a live organization or
// billing account, so they carry labels, not owner references.
const (
	// managedByLabel marks a resource CRM provisioned.
	managedByLabel = "app.kubernetes.io/managed-by"
	managedByValue = "crm.miloapis.com"
	// onboardingUIDLabel is the UID of the onboarding that provisioned a
	// resource. It is the authority: a new onboarding can reuse a name,
	// never a UID. The onboarding's name is in onboardingAnnotation, since
	// a name can be longer than a label value allows.
	onboardingUIDLabel = "crm.miloapis.com/organization-onboarding-uid"
	// displayNameAnnotation is the organization's human-readable name.
	displayNameAnnotation = "kubernetes.io/display-name"
)

// provisioningFieldManager is the field manager the provisioning controller
// applies with, so it owns only the fields it sets.
const provisioningFieldManager = "crm-operator-provisioning"

// OrganizationName is the organization an onboarding provisions: named after
// the onboarding's UID, so a retry or restart finds the one it created. Milo
// requires organization names to start with "org-" and be at most 50
// characters; a UID is 36.
func OrganizationName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "org-" + string(onboarding.UID)
}

// BillingAccountName is the billing account an onboarding provisions, in its
// organization's namespace.
func BillingAccountName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "onboarding-" + string(onboarding.UID)
}

// BillingArrangementName is the Invoice BillingArrangement an onboarding
// provisions for its billing account. One stable name means a retry never
// creates a second, overlapping arrangement.
func BillingArrangementName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "onboarding-" + string(onboarding.UID)
}

// provenance is the labels and annotations every provisioned resource
// carries.
func provenance(onboarding *crmv1alpha1.OrganizationOnboarding) (labels, annotations map[string]string) {
	return map[string]string{
		managedByLabel:     managedByValue,
		onboardingUIDLabel: string(onboarding.UID),
	}, map[string]string{
		onboardingAnnotation: onboarding.Name,
	}
}

// provisionedBy reports whether obj was provisioned by onboarding.
func provisionedBy(obj metav1.Object, onboarding *crmv1alpha1.OrganizationOnboarding) bool {
	return obj.GetLabels()[onboardingUIDLabel] == string(onboarding.UID)
}

// organizationApply is the Organization an onboarding provisions from its
// submission. Milo publishes no apply configurations, so it is built from
// Milo's typed Organization and sent as an unstructured apply.
func organizationApply(onboarding *crmv1alpha1.OrganizationOnboarding, submission *crmv1alpha1.OnboardingSubmission) (*unstructured.Unstructured, error) {
	labels, annotations := provenance(onboarding)
	org := &resourcemanagerv1alpha1.Organization{
		TypeMeta: metav1.TypeMeta{
			APIVersion: resourcemanagerv1alpha1.GroupVersion.String(),
			Kind:       "Organization",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        OrganizationName(onboarding),
			Labels:      labels,
			Annotations: annotations,
		},
	}
	if details := submission.Spec.OrganizationDetails; details != nil {
		if details.DisplayName != "" {
			org.Annotations[displayNameAnnotation] = details.DisplayName
		}
		org.Spec.ContactInfo = organizationContact(details.ContactInfo, billingContactOf(submission))
	} else {
		org.Spec.ContactInfo = organizationContact(nil, billingContactOf(submission))
	}

	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(org)
	if err != nil {
		return nil, fmt.Errorf("converting organization: %w", err)
	}
	// Only what CRM sets is applied: status belongs to Milo, and the
	// creation timestamp to the API server.
	delete(content, "status")
	unstructured.RemoveNestedField(content, "metadata", "creationTimestamp")
	return &unstructured.Unstructured{Object: content}, nil
}

// organizationContact is the organization's contact. Milo requires a name and
// an email whenever a contact is set, and only marks an organization ready
// once it has both, so a missing name or email is taken from the billing
// contact, which the customer must complete to submit.
func organizationContact(contact *crmv1alpha1.OnboardingContactInfo, billing *crmv1alpha1.OnboardingBillingContactInfo) *resourcemanagerv1alpha1.OrganizationContactInfo {
	out := &resourcemanagerv1alpha1.OrganizationContactInfo{}
	if contact != nil {
		out.Name = contact.Name
		out.Email = contact.Email
		out.BusinessName = contact.BusinessName
		out.Address = organizationAddress(contact.Address)
	}
	if billing != nil {
		if out.Name == "" {
			out.Name = billing.Name
		}
		if out.Email == "" {
			out.Email = billing.Email
		}
		if out.BusinessName == "" {
			out.BusinessName = billing.BusinessName
		}
	}
	if *out == (resourcemanagerv1alpha1.OrganizationContactInfo{}) {
		return nil
	}
	return out
}

func organizationAddress(address *crmv1alpha1.PostalAddress) *resourcemanagerv1alpha1.OrganizationAddress {
	if address == nil {
		return nil
	}
	return &resourcemanagerv1alpha1.OrganizationAddress{
		Country:    address.Country,
		Line1:      address.Line1,
		Line2:      address.Line2,
		City:       address.City,
		Region:     address.Region,
		PostalCode: address.PostalCode,
	}
}

// billingAccountApply is the BillingAccount an onboarding provisions from its
// submission, in its organization's namespace: the currency staff chose, and
// the billing contact and tax registrations the customer completed. Payment
// terms are left to Billing, which always applies its standard terms.
func billingAccountApply(onboarding *crmv1alpha1.OrganizationOnboarding, organization string, submission *crmv1alpha1.OnboardingSubmission) *billingapply.BillingAccountApplyConfiguration {
	labels, annotations := provenance(onboarding)
	spec := billingapply.BillingAccountSpec().
		WithCurrencyCode(string(submission.Status.Terms.Billing.Currency))
	if contact := billingContactOf(submission); contact != nil {
		spec.WithContactInfo(billingContact(contact))
	}
	if details := submission.Spec.Billing; details != nil {
		for _, taxID := range details.TaxIDs {
			spec.WithTaxIDs(billingapply.TaxID().WithType(taxID.Type).WithValue(taxID.Value))
		}
	}
	return billingapply.BillingAccount(BillingAccountName(onboarding), resourcemanagerv1alpha1.OrganizationNamespace(organization)).
		WithLabels(labels).
		WithAnnotations(annotations).
		WithSpec(spec)
}

func billingContact(contact *crmv1alpha1.OnboardingBillingContactInfo) *billingapply.BillingContactInfoApplyConfiguration {
	out := billingapply.BillingContactInfo().WithEmail(contact.Email)
	if contact.Name != "" {
		out.WithName(contact.Name)
	}
	if contact.BusinessName != "" {
		out.WithBusinessName(contact.BusinessName)
	}
	if len(contact.InvoiceEmails) > 0 {
		out.WithInvoiceEmails(contact.InvoiceEmails...)
	}
	if address := contact.Address; address != nil {
		a := billingapply.BillingAddress().WithCountry(address.Country)
		if address.Line1 != "" {
			a.WithLine1(address.Line1)
		}
		if address.Line2 != "" {
			a.WithLine2(address.Line2)
		}
		if address.City != "" {
			a.WithCity(address.City)
		}
		if address.Region != "" {
			a.WithRegion(address.Region)
		}
		if address.PostalCode != "" {
			a.WithPostalCode(address.PostalCode)
		}
		out.WithAddress(a)
	}
	return out
}

// billingArrangementApply is the Invoice BillingArrangement that grants an
// Invoice onboarding its terms. It has no applicationRef: Billing supports
// this sales-led grant without a customer application or review. Billing's
// standard terms apply; CRM sets no net days or credit limit. The reason ties
// it to the onboarding and the staff User who authorized invoicing.
func billingArrangementApply(onboarding *crmv1alpha1.OrganizationOnboarding, organization string, submission *crmv1alpha1.OnboardingSubmission) *billingapply.BillingArrangementApplyConfiguration {
	labels, annotations := provenance(onboarding)
	terms := submission.Status.Terms
	invoice := billingapply.InvoiceArrangementTerms()
	if terms.Billing.AgreementReference != "" {
		invoice.WithAgreementReference(terms.Billing.AgreementReference)
	}
	if billing := submission.Spec.Billing; billing != nil && billing.Invoice != nil {
		details := billing.Invoice
		if details.PurchaseOrderNumber != "" {
			invoice.WithPurchaseOrderNumber(details.PurchaseOrderNumber)
		}
		if details.AccountsPayableEmail != "" {
			invoice.WithAccountsPayableEmail(details.AccountsPayableEmail)
		}
	}
	return billingapply.BillingArrangement(BillingArrangementName(onboarding), resourcemanagerv1alpha1.OrganizationNamespace(organization)).
		WithLabels(labels).
		WithAnnotations(annotations).
		WithSpec(billingapply.BillingArrangementSpec().
			WithBillingAccountRef(billingapply.BillingAccountRef().WithName(BillingAccountName(onboarding))).
			WithType(billingv1alpha1.BillingArrangementTypeInvoice).
			WithInvoice(invoice).
			WithReason(arrangementReason(onboarding, terms)))
}

// arrangementReason is the internal reason Billing requires on an
// arrangement, generated from the staff-authorized onboarding.
func arrangementReason(onboarding *crmv1alpha1.OrganizationOnboarding, terms *crmv1alpha1.OnboardingSubmissionTerms) string {
	reason := fmt.Sprintf("Invoice billing granted by CRM onboarding %s (%s) for Company %s", onboarding.Name, onboarding.UID, terms.CompanyRef.Name)
	if auth := terms.InvoiceAuthorization; auth != nil {
		reason += fmt.Sprintf(", authorized by User %s at %s", auth.UserRef.Name, auth.Time.UTC().Format("2006-01-02T15:04:05Z"))
	}
	return reason
}

func billingContactOf(submission *crmv1alpha1.OnboardingSubmission) *crmv1alpha1.OnboardingBillingContactInfo {
	if submission.Spec.Billing == nil {
		return nil
	}
	return submission.Spec.Billing.ContactInfo
}

// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// OnboardingPhase is where an OrganizationOnboarding is in its lifecycle.
//
// +kubebuilder:validation:Enum=Draft;Invited;InProgress;Completing;Complete;Cancelled
type OnboardingPhase string

const (
	// OnboardingPhaseDraft is an onboarding staff are still preparing. No
	// invitation has been sent.
	OnboardingPhaseDraft OnboardingPhase = "Draft"
	// OnboardingPhaseInvited is an onboarding whose invitation has been sent
	// but not yet redeemed.
	OnboardingPhaseInvited OnboardingPhase = "Invited"
	// OnboardingPhaseInProgress is an onboarding the customer has opened and
	// is completing.
	OnboardingPhaseInProgress OnboardingPhase = "InProgress"
	// OnboardingPhaseCompleting is an onboarding the customer has submitted,
	// while CRM finishes setting up the organization, billing, and
	// administrator access.
	OnboardingPhaseCompleting OnboardingPhase = "Completing"
	// OnboardingPhaseComplete is an onboarding whose organization is ready to
	// use.
	OnboardingPhaseComplete OnboardingPhase = "Complete"
	// OnboardingPhaseCancelled is an onboarding staff ended before it
	// completed. It is final; staff start a new onboarding if the deal
	// resumes.
	OnboardingPhaseCancelled OnboardingPhase = "Cancelled"
)

// BillingCurrency is an ISO 4217 currency code Billing can bill in.
//
// +kubebuilder:validation:Enum=USD
type BillingCurrency string

const (
	// BillingCurrencyUSD is US dollars.
	BillingCurrencyUSD BillingCurrency = "USD"
)

// PaymentArrangement is how the customer will pay.
//
// +kubebuilder:validation:Enum=Card;Invoice
type PaymentArrangement string

const (
	// PaymentArrangementCard means the customer adds a payment method during
	// onboarding.
	PaymentArrangementCard PaymentArrangement = "Card"
	// PaymentArrangementInvoice means the customer is invoiced on Billing's
	// standard terms and adds no payment method. CRM grants it with an
	// Invoice BillingArrangement.
	PaymentArrangementInvoice PaymentArrangement = "Invoice"
)

// OrganizationOnboardingSpec is what staff prepare to set up one
// organization. Only staff write it; the customer completes the details in
// their OnboardingSubmission, which CRM seeds from this spec.
//
// The Company and Opportunity never change. Once the onboarding is sent, its
// details and billing are locked too, and only cancelled can still be set:
// the customer makes any corrections in their submission. Once it is
// submitted, completed, or cancelled, nothing in the spec can change.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.cancelled) || !oldSelf.cancelled || (has(self.cancelled) && self.cancelled)",message="a cancelled onboarding can't be reopened; start a new onboarding"
type OrganizationOnboardingSpec struct {
	// CompanyRef is the Company the organization is for. It can't be changed.
	// The Company must exist. The Company owns the onboarding: deleting the
	// Company deletes the onboarding, but never the organization it created.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="companyRef can't be changed"
	CompanyRef CompanyReference `json:"companyRef"`

	// OpportunityRef is the Opportunity the onboarding started from. It can't
	// be changed. An Opportunity can have more than one onboarding, each
	// setting up its own organization.
	// The Opportunity must exist and be with this onboarding's Company.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="opportunityRef can't be changed"
	OpportunityRef OpportunityReference `json:"opportunityRef"`

	// OrganizationDetails are the details of the organization to create, as
	// staff prepare them. The customer completes and corrects them in their
	// submission.
	//
	// +optional
	OrganizationDetails *OnboardingOrganizationDetails `json:"organizationDetails,omitempty"`

	// Billing is how the organization will be billed.
	//
	// +kubebuilder:validation:Required
	Billing OnboardingBilling `json:"billing"`

	// Cancelled, when true, asks CRM to cancel the onboarding: it revokes
	// every invitation and moves the onboarding to Cancelled, which is final.
	// It can't be set back to false, or set once the onboarding is
	// submitted. The onboarding is kept as a record.
	//
	// +optional
	Cancelled bool `json:"cancelled,omitempty"`
}

// OnboardingOrganizationDetails are the details CRM sets on the Milo
// Organization (resourcemanager.miloapis.com). They follow the Organization's
// fields; all are optional while the onboarding is a draft.
type OnboardingOrganizationDetails struct {
	// DisplayName is the organization's human-readable name. A submission
	// needs it to be submitted.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:XValidation:rule="!self.matches('^[[:space:]]*$')",message="must not be blank"
	DisplayName string `json:"displayName,omitempty"`

	// ContactInfo is who the organization is and how to reach them.
	//
	// +optional
	ContactInfo *OnboardingContactInfo `json:"contactInfo,omitempty"`
}

// OnboardingBilling is the billing for the organization: the terms staff
// agree with the customer, and the details the customer completes.
//
// +kubebuilder:validation:XValidation:rule="!has(self.invoice) || self.paymentArrangement == 'Invoice'",message="invoice details can only be set when paymentArrangement is Invoice"
type OnboardingBilling struct {
	OnboardingBillingTerms   `json:",inline"`
	OnboardingBillingDetails `json:",inline"`
}

// OnboardingBillingTerms are the billing terms staff agree with the customer.
// They can't be changed once the onboarding is sent; the customer accepts
// them, as recorded in their submission's status.
//
// +kubebuilder:validation:XValidation:rule="!has(self.agreementReference) || self.paymentArrangement == 'Invoice'",message="an agreement reference can only be set when paymentArrangement is Invoice"
type OnboardingBillingTerms struct {
	// Currency is the billing account's currency. Staff choose it, and it
	// can't be changed once the onboarding is sent. Billing only bills in USD
	// today; more currencies are added here when Billing supports them.
	//
	// +kubebuilder:validation:Required
	Currency BillingCurrency `json:"currency"`

	// PaymentArrangement is how the customer will pay: Card or Invoice. Staff
	// choose it, and it can't be changed once the onboarding is sent.
	// Defaults to Card.
	//
	// +optional
	// +kubebuilder:default=Card
	PaymentArrangement PaymentArrangement `json:"paymentArrangement,omitempty"`

	// AgreementReference identifies the signed MSA or order form invoices
	// follow, when the arrangement is Invoice. Without one, the standard terms
	// of service apply. It can't be changed once the onboarding is sent.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	AgreementReference string `json:"agreementReference,omitempty"`
}

// OnboardingBillingDetails are the billing details staff prepare and the
// customer completes and corrects in their submission.
type OnboardingBillingDetails struct {
	// ContactInfo is the billing contact and the address invoices are issued
	// to. It follows the BillingAccount's contactInfo
	// (billing.miloapis.com). CRM never stores payment credentials.
	//
	// +optional
	ContactInfo *OnboardingBillingContactInfo `json:"contactInfo,omitempty"`

	// TaxIDs are the organization's tax registrations, such as a VAT number,
	// printed on invoices. They follow the BillingAccount's taxIds: one
	// entry per type.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=10
	TaxIDs []TaxID `json:"taxIds,omitempty"`

	// Invoice holds details for invoices, when the payment arrangement is
	// Invoice. CRM sets them on the Invoice BillingArrangement it creates.
	// Billing's standard terms always apply; custom terms are out of scope.
	//
	// +optional
	Invoice *OnboardingInvoiceDetails `json:"invoice,omitempty"`
}

// TaxID is a tax registration. It follows the BillingAccount's taxIds.
type TaxID struct {
	// Type is the tax registration scheme, written as
	// <jurisdiction>_<scheme>, such as gb_vat, eu_vat, or us_ein.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z]{2}_[a-z][a-z_]*$')",message="must be <jurisdiction>_<scheme>, such as gb_vat, eu_vat, or us_ein"
	Type string `json:"type"`

	// Value is the registration number, such as GB123456789.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:XValidation:rule="!self.matches('^[[:space:]]*$')",message="must not be blank"
	Value string `json:"value"`
}

// OnboardingInvoiceDetails are details printed on or attached to invoices.
// They follow the invoice terms on Billing's BillingArrangement, without the
// terms themselves: no net days or credit limit.
type OnboardingInvoiceDetails struct {
	// PurchaseOrderNumber is the customer's purchase order number, printed
	// on invoices.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=64
	PurchaseOrderNumber string `json:"purchaseOrderNumber,omitempty"`

	// AccountsPayableEmail receives invoices in addition to the billing
	// contact. Billing only accepts a plain address with letters, digits,
	// and . _ % + - before the @, so CRM accepts no more.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-zA-Z0-9%+_-]+([.][a-zA-Z0-9%+_-]+)*@[a-zA-Z0-9-]+([.][a-zA-Z0-9-]+)*[.][a-zA-Z]{2,}$')",message="must be an email address Billing accepts: letters, digits, and . _ % + - before the @, such as jane@example.com"
	AccountsPayableEmail string `json:"accountsPayableEmail,omitempty"`
}

// OnboardingContactInfo is who an organization is and how to reach them. It
// follows the Organization's contactInfo. Milo requires a name and an email
// on an organization's contact, so CRM fills in any the customer leaves empty
// from the billing contact, which a submission needs to be submitted.
type OnboardingContactInfo struct {
	// Name is the display name of the primary contact.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Name string `json:"name,omitempty"`

	// Email is the primary contact email.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:XValidation:rule="self.matches('^[^@[:space:]]+@[^@[:space:]]+[.][^@[:space:]]+$')",message="must be an email address, such as jane@example.com"
	Email string `json:"email,omitempty"`

	// BusinessName is the legal entity or company name.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	BusinessName string `json:"businessName,omitempty"`

	// Address is the organization's postal address.
	//
	// +optional
	Address *PostalAddress `json:"address,omitempty"`
}

// OnboardingBillingContactInfo is the billing contact. It follows the
// BillingAccount's contactInfo.
type OnboardingBillingContactInfo struct {
	// Name is the individual billing contact.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Name string `json:"name,omitempty"`

	// Email is the billing contact's email. It receives billing
	// notifications, and invoices when invoiceEmails is empty. Billing only
	// accepts letters, digits, and . _ % + - before the @, so CRM accepts no
	// more.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-zA-Z0-9%+_-]+([.][a-zA-Z0-9%+_-]+)*@[a-zA-Z0-9-]+([.][a-zA-Z0-9-]+)*[.][a-zA-Z]{2,}$')",message="must be an email address Billing accepts: letters, digits, and . _ % + - before the @, such as jane@example.com"
	Email string `json:"email,omitempty"`

	// BusinessName is the legal entity that pays, printed on invoices.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	BusinessName string `json:"businessName,omitempty"`

	// InvoiceEmails is where invoices are emailed. It allows one entry:
	// BillingAccount accepts up to 10, but Billing only ever sends to the
	// first, so a second would be silently ignored.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=1
	// +kubebuilder:validation:items:MaxLength=254
	// +kubebuilder:validation:items:XValidation:rule="self.matches('^[a-zA-Z0-9%+_-]+([.][a-zA-Z0-9%+_-]+)*@[a-zA-Z0-9-]+([.][a-zA-Z0-9-]+)*[.][a-zA-Z]{2,}$')",message="must be an email address Billing accepts: letters, digits, and . _ % + - before the @, such as jane@example.com"
	InvoiceEmails []string `json:"invoiceEmails,omitempty"`

	// Address is the postal address invoices are issued to.
	//
	// +optional
	Address *PostalAddress `json:"address,omitempty"`
}

// PostalAddress is a postal address. It follows the address on the
// Organization and the BillingAccount.
type PostalAddress struct {
	// Country is the ISO 3166-1 alpha-2 country code, such as US or GB. It
	// is optional so a partly entered address can be saved, but the
	// Organization and the BillingAccount require it, so a submission with
	// an address needs its country to be submitted.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.matches('^[A-Z]{2}$')",message="must be a two-letter country code, such as US or GB"
	Country string `json:"country,omitempty"`

	// Line1 is the first line of the street address.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Line1 string `json:"line1,omitempty"`

	// Line2 is the second line of the street address.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Line2 string `json:"line2,omitempty"`

	// City is the locality.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	City string `json:"city,omitempty"`

	// Region is the state, province, or county.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Region string `json:"region,omitempty"`

	// PostalCode is the postal or zip code.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=32
	PostalCode string `json:"postalCode,omitempty"`
}

// OrganizationOnboardingStatus is the onboarding's progress, written only by
// CRM. Staff roles can read it but not change it, so clients can't set
// completion state. Fields may change once the action API is built.
//
// The submission record and the links to what the onboarding created can't
// be changed or removed once set; currentInvitationRef can, since a resend or
// replacement moves it.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.submission) || (has(self.submission) && self.submission == oldSelf.submission)",message="submission can't be changed or removed once recorded"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.organizationRef) || (has(self.organizationRef) && self.organizationRef == oldSelf.organizationRef)",message="organizationRef can't be changed or removed once set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.billingAccountRef) || (has(self.billingAccountRef) && self.billingAccountRef == oldSelf.billingAccountRef)",message="billingAccountRef can't be changed or removed once set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.completionTime) || (has(self.completionTime) && self.completionTime == oldSelf.completionTime)",message="completionTime can't be changed or removed once set"
// +kubebuilder:validation:XValidation:rule="!has(self.completionTime) || (has(self.phase) && self.phase == 'Complete')",message="completionTime is only set on a Complete onboarding"
type OrganizationOnboardingStatus struct {
	// Phase is where the onboarding is in its lifecycle. An onboarding with
	// no phase yet is a draft. CRM's invitation controller moves it to
	// Invited when the first invitation is sent and to Cancelled when staff
	// cancel it; redemption (#14) and completion (#16) move it further.
	//
	// +optional
	Phase OnboardingPhase `json:"phase,omitempty"`

	// CurrentInvitationRef is the onboarding's one current invitation. Only
	// this invitation can be redeemed or used; a resend or replacement moves
	// it, so older links stop working. The invitation must exist and be for
	// this onboarding.
	// CRM sets it to the newest live invitation.
	//
	// +optional
	CurrentInvitationRef *OnboardingInvitationReference `json:"currentInvitationRef,omitempty"`

	// InvoiceAuthorization records the staff User who authorized Invoice
	// billing and when. It is the evidence that invoicing was authorized; a
	// customer can't grant it. When CRM first sends an onboarding whose
	// payment arrangement is Invoice, it records the invitation's inviter
	// here: sending is when staff commit to the terms, which lock then.
	//
	// +optional
	InvoiceAuthorization *InvoiceAuthorization `json:"invoiceAuthorization,omitempty"`

	// Submission records the customer's submission: which one, who submitted
	// it, and when. CRM records it when it
	// takes the current invitation's submission as final, and moves the
	// onboarding to Completing in the same write. Once set, it can't be
	// changed or removed.
	//
	// +optional
	Submission *OnboardingSubmissionRecord `json:"submission,omitempty"`

	// OrganizationRef is the organization this onboarding created. It stays
	// linked after completion; deleting the onboarding never deletes it. The
	// organization must exist and be one the onboarding's Company links in
	// spec.organizationRefs, so CRM links it there first. Once set, it can't
	// be changed or removed.
	//
	// CRM sets it once it has created the organization from the submission.
	//
	// +optional
	OrganizationRef *OrganizationReference `json:"organizationRef,omitempty"`

	// BillingAccountRef is the BillingAccount this onboarding created, in the
	// organization's namespace. Deleting the onboarding never deletes it. It
	// must exist in the namespace of organizationRef, which must be set.
	// Once set, it can't be changed or removed.
	//
	// CRM sets it once it has created the billing account from the
	// submission.
	//
	// +optional
	BillingAccountRef *BillingAccountReference `json:"billingAccountRef,omitempty"`

	// CompletionTime is when the onboarding completed: when the organization,
	// billing, and administrator access were all ready and CRM moved it to
	// Complete. It is kept as a historical record even if the organization or
	// billing changes later. Once set, it can't be changed or removed.
	//
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// Conditions report progress and anything blocking it. Once the
	// onboarding is submitted, CRM provisions what the submission describes
	// and reports each resource in its own condition:
	//
	//   - OrganizationReady: the organization exists with the submission's
	//     details and is linked to the Company.
	//   - BillingAccountReady: the billing account exists with the
	//     submission's currency and billing details.
	//   - BillingArrangementReady: Invoice only. The Invoice
	//     BillingArrangement exists and Billing reports it Active; a scheduled
	//     arrangement doesn't count.
	//   - PaymentReady: Billing reports the billing account PaymentReady. For
	//     Card, once the customer adds a payment method; for Invoice, it also
	//     needs BillingArrangementReady, so an unrelated card isn't taken as
	//     proof invoicing was granted.
	//
	// A condition is False with reason ObjectExists when a resource with the
	// expected name exists but wasn't created by this onboarding (CRM leaves
	// it untouched and waits for staff to resolve it), and ApplyFailed when
	// the write was refused (CRM retries).
	//
	// Then CRM makes the submitter the organization's administrator and
	// completes the onboarding:
	//
	//   - PlatformAccessReady: the submitter's Milo PlatformAccess is
	//     Approved. It is reported from redemption on, so a rejection shows
	//     even before the customer submits. CRM approves a Pending one from
	//     redemption until the onboarding completes. It never overrides
	//     Rejected or Suspended: the condition is False with reason
	//     PlatformAccessDenied, and the onboarding waits until the platform
	//     approves the User. A replaced invitation removes it.
	//   - AdministratorReady: the submitter's OrganizationMembership,
	//     member-<user> in the organization's namespace, has the owner
	//     role. CRM grants it once the organization exists and doesn't wait
	//     for Milo to apply it. Later administrator changes use
	//     Milo's membership workflow; CRM never changes or deletes it.
	//   - OwnerNotified: the Opportunity owner's completion email was
	//     delivered. It is reported after completion, and a failed email
	//     never reverses it.
	//
	// While these are pending the onboarding stays Completing, which the
	// portal shows as "Finishing setup". CRM moves it to Complete once every
	// condition before OwnerNotified is True, and from then on stops writing
	// to the organization, billing, and membership.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the spec generation the status reflects.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// OnboardingSubmissionRecord is the submission CRM took as final.
type OnboardingSubmissionRecord struct {
	// SubmissionRef is the submission, which belongs to the onboarding's
	// current invitation. Provisioning reads it.
	//
	// +kubebuilder:validation:Required
	SubmissionRef OnboardingSubmissionReference `json:"submissionRef"`

	// SubmittedBy is the User who submitted it: the invitation's redeemer,
	// the only User who can write the submission. They become the
	// organization's first administrator.
	//
	// +kubebuilder:validation:Required
	SubmittedBy UserReference `json:"submittedBy"`

	// Time is when CRM took the submission as final.
	//
	// +kubebuilder:validation:Required
	Time metav1.Time `json:"time"`
}

// InvoiceAuthorization records who authorized Invoice billing and when.
type InvoiceAuthorization struct {
	// UserRef is the staff User who authorized invoicing. The User must exist.
	//
	// +kubebuilder:validation:Required
	UserRef UserReference `json:"userRef"`

	// Time is when invoicing was authorized.
	//
	// +kubebuilder:validation:Required
	Time metav1.Time `json:"time"`
}

// OrganizationOnboarding is the setup journey for one customer organization:
// the details sales prepares, the billing choices, and the progress toward
// completion. Resends and replacements of its invitation continue the same
// onboarding; only a new onboarding creates another organization. It is
// cluster-scoped and managed only by Milo staff.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Company",type=string,JSONPath=`.spec.companyRef.name`
// +kubebuilder:printcolumn:name="Opportunity",type=string,JSONPath=`.spec.opportunityRef.name`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Currency",type=string,JSONPath=`.spec.billing.currency`
// +kubebuilder:printcolumn:name="Payment",type=string,JSONPath=`.spec.billing.paymentArrangement`
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || !has(oldSelf.status.phase) || oldSelf.status.phase == 'Draft' || (has(self.spec.organizationDetails) == has(oldSelf.spec.organizationDetails) && (!has(self.spec.organizationDetails) || self.spec.organizationDetails == oldSelf.spec.organizationDetails) && self.spec.billing == oldSelf.spec.billing)",message="the onboarding was sent; its details and billing can't be changed. The customer corrects them in their submission",fieldPath=".spec"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || !has(oldSelf.status.phase) || !(oldSelf.status.phase in ['Completing', 'Complete', 'Cancelled']) || self.spec == oldSelf.spec",message="the onboarding was submitted or cancelled; its details can't be changed",fieldPath=".spec"
// +kubebuilder:printcolumn:name="Organization",type=string,JSONPath=`.status.organizationRef.name`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type OrganizationOnboarding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OrganizationOnboardingSpec   `json:"spec"`
	Status OrganizationOnboardingStatus `json:"status,omitempty"`
}

// OrganizationOnboardingList contains a list of OrganizationOnboardings.
//
// +kubebuilder:object:root=true
type OrganizationOnboardingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OrganizationOnboarding `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &OrganizationOnboarding{}, &OrganizationOnboardingList{})
		metav1.AddToGroupVersion(scheme, GroupVersion)
		return nil
	})
}

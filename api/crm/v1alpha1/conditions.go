// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

// OrganizationOnboarding condition types and reasons.
const (
	// ConditionOrganizationReady is True once the organization exists with
	// the submission's details and is linked to the Company.
	ConditionOrganizationReady = "OrganizationReady"
	// ConditionAdministratorReady is True once the submitter's
	// OrganizationMembership has the owner role.
	ConditionAdministratorReady = "AdministratorReady"
	// ConditionBillingAccountReady is True once the billing account exists
	// with the submission's currency and billing details, and Billing reports
	// it Ready.
	ConditionBillingAccountReady = "BillingAccountReady"
	// ConditionBillingArrangementReady, for Invoice only, is True once the
	// Invoice BillingArrangement exists and Billing reports it in effect on
	// the billing account.
	ConditionBillingArrangementReady = "BillingArrangementReady"
	// ConditionPaymentReady mirrors Billing's PaymentReady on the billing
	// account. For Invoice, it also needs BillingArrangementReady.
	ConditionPaymentReady = "PaymentReady"
	// ConditionPlatformAccessReady is True once the redeemer/submitter's
	// PlatformAccess is Approved.
	ConditionPlatformAccessReady = "PlatformAccessReady"
	// ConditionOwnerNotified mirrors the delivery of the Opportunity owner's
	// completion email.
	ConditionOwnerNotified = "OwnerNotified"

	ReasonReady                    = "Ready"
	ReasonObjectExists             = "ObjectExists"
	ReasonApplyFailed              = "ApplyFailed"
	ReasonSubmissionMissing        = "SubmissionMissing"
	ReasonInvoiceNotAuthorized     = "InvoiceNotAuthorized"
	ReasonWaitingForOrganization   = "WaitingForOrganization"
	ReasonWaitingForAccount        = "WaitingForBillingAccount"
	ReasonAccountProvisioning      = "Provisioning"
	ReasonArrangementActive        = "Active"
	ReasonArrangementNotActive     = "ArrangementNotActive"
	ReasonWaitingForBilling        = "WaitingForBilling"
	ReasonWaitingForPlatformAccess = "WaitingForPlatformAccess"
	ReasonPlatformAccessDenied     = "PlatformAccessDenied"
	ReasonApproved                 = "Approved"
	ReasonSending                  = "Sending"
	ReasonOwnerNotFound            = "OwnerNotFound"
)

// OnboardingInvitation condition types and reasons.
const (
	// ConditionRevoked is True on an invitation that no longer works; the
	// reason says why.
	ConditionRevoked = "Revoked"
	// ConditionExpired is True on an invitation that expired unredeemed.
	ConditionExpired = "Expired"
	// ConditionDelivered mirrors the Delivered condition of the invitation's
	// Email.
	ConditionDelivered = "Delivered"
	// ConditionRedeemed is False on a sent invitation CRM can't redeem; the
	// reason says why. It is removed once the invitation is redeemed.
	ConditionRedeemed = "Redeemed"

	ReasonRevokedByStaff      = "RevokedByStaff"
	ReasonSuperseded          = "Superseded"
	ReasonOnboardingCancelled = "OnboardingCancelled"
	ReasonNotRedeemedInTime   = "NotRedeemedInTime"
	ReasonOnboardingSubmitted = "OnboardingSubmitted"
	ReasonMultipleUsersMatch  = "MultipleUsersMatch"
)

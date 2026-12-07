// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// objectExistsRecheck is how often CRM looks again at a name taken by a
// resource it didn't provision. It can't watch for staff resolving it: the
// cache only holds what CRM provisioned.
const objectExistsRecheck = 5 * time.Minute

// provisioning is one pass over a Completing onboarding.
type provisioning struct {
	onboarding *crmv1alpha1.OrganizationOnboarding
	submission *crmv1alpha1.OnboardingSubmission
	// account is the onboarding's billing account, once Billing has set it
	// up.
	account *billingv1alpha1.BillingAccount
	// recheckAfter is set when a step found its name taken by a resource
	// CRM didn't provision, which CRM can't watch.
	recheckAfter time.Duration
}

// reconcileCompleting sets up what the customer's submission describes, one
// step at a time: the organization, its first administrator, the billing
// account, and, for Invoice, the billing arrangement. Each step reports a
// condition on the onboarding. A step that isn't ready yet marks the ones
// after it as waiting and ends the pass; what it waits for brings CRM back.
// Once every step and the submitter's platform access are ready, the
// onboarding completes.
func (r *OnboardingReconciler) reconcileCompleting(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) (ctrl.Result, error) {
	if onboarding.Status.Submission == nil {
		return ctrl.Result{}, nil
	}

	p := &provisioning{onboarding: onboarding}
	submission, err := r.submissionToProvision(ctx, p)
	if err != nil {
		return ctrl.Result{}, err
	}
	p.submission = submission

	// The submitter's platform access doesn't depend on anything CRM
	// provisions, so it is checked on every pass.
	if err := r.reconcilePlatformAccess(ctx, onboarding, onboarding.Status.Submission.SubmittedBy.Name); err != nil {
		return ctrl.Result{}, err
	}

	if ready, err := r.reconcileOrganization(ctx, p); !ready {
		p.waitFor(crmv1alpha1.ConditionOrganizationReady)
		return p.result(), err
	}

	if err := r.reconcileAdministrator(ctx, p); err != nil {
		return ctrl.Result{}, err
	}

	if ready, err := r.reconcileBillingAccount(ctx, p); !ready {
		p.waitFor(crmv1alpha1.ConditionBillingAccountReady)
		return p.result(), err
	}

	if p.invoice() {
		if ready, err := r.reconcileBillingArrangement(ctx, p); !ready {
			p.waitFor(crmv1alpha1.ConditionBillingArrangementReady)
			return p.result(), err
		}
	} else {
		apimeta.RemoveStatusCondition(&onboarding.Status.Conditions, crmv1alpha1.ConditionBillingArrangementReady)
	}

	p.syncPaymentReady()

	if !p.readyToComplete() {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.completeOnboarding(ctx, p)
}

// submissionToProvision reads the submission CRM took as final. Without it
// or its terms, CRM can't provision anything.
func (r *OnboardingReconciler) submissionToProvision(ctx context.Context, p *provisioning) (*crmv1alpha1.OnboardingSubmission, error) {
	name := p.onboarding.Status.Submission.SubmissionRef.Name

	submission := &crmv1alpha1.OnboardingSubmission{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: name}, submission); {
	case apierrors.IsNotFound(err) || (err == nil && submission.Status.Terms == nil):
		p.set(crmv1alpha1.ConditionOrganizationReady, metav1.ConditionFalse, crmv1alpha1.ReasonSubmissionMissing,
			fmt.Sprintf("Submission %s or its terms are missing; CRM can't provision without them.", name))
		p.waitFor(crmv1alpha1.ConditionOrganizationReady)
		return nil, fmt.Errorf("submission %s or its terms are missing", name)
	case err != nil:
		return nil, fmt.Errorf("reading submission %s: %w", name, err)
	}
	return submission, nil
}

// reconcileOrganization applies the onboarding's Organization, links it to
// the Company, and records it on the onboarding.
func (r *OnboardingReconciler) reconcileOrganization(ctx context.Context, p *provisioning) (bool, error) {
	name := OrganizationName(p.onboarding)
	if free, err := r.getProvisioned(ctx, p, crmv1alpha1.ConditionOrganizationReady, "Organization", types.NamespacedName{Name: name}, &resourcemanagerv1alpha1.Organization{}); !free {
		return false, err
	}

	org, err := organizationApply(p.onboarding, p.submission)
	if err != nil {
		return false, err
	}
	if err := r.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(org), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return false, p.failed(crmv1alpha1.ConditionOrganizationReady, fmt.Sprintf("Organization %s", name), err)
	}

	// The onboarding can only name an organization its Company links, so the
	// link comes first.
	company := p.submission.Status.Terms.CompanyRef.Name
	if err := r.linkCompany(ctx, company, name); err != nil {
		return false, p.failed(crmv1alpha1.ConditionOrganizationReady, fmt.Sprintf("linking organization %s to Company %s", name, company), err)
	}

	p.onboarding.Status.OrganizationRef = &crmv1alpha1.OrganizationReference{Name: name}
	p.set(crmv1alpha1.ConditionOrganizationReady, metav1.ConditionTrue, crmv1alpha1.ReasonReady,
		fmt.Sprintf("Organization %s is set up and linked to Company %s.", name, company))
	return true, nil
}

// linkCompany adds the organization to the Company's organizationRefs, unless
// it is already there.
func (r *OnboardingReconciler) linkCompany(ctx context.Context, companyName, organization string) error {
	company := &crmv1alpha1.Company{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: companyName}, company); err != nil {
		return err
	}
	for _, ref := range company.Spec.OrganizationRefs {
		if ref.Name == organization {
			return nil
		}
	}
	company.Spec.OrganizationRefs = append(company.Spec.OrganizationRefs, crmv1alpha1.OrganizationReference{Name: organization})
	return r.Client.Update(ctx, company)
}

// reconcileAdministrator makes the submitter the organization's first
// administrator: it creates their OrganizationMembership with Milo's owner
// role, or adds the role to the membership they already have. Milo applies
// the role on its own, so CRM doesn't wait for it.
func (r *OnboardingReconciler) reconcileAdministrator(ctx context.Context, p *provisioning) error {
	organization := p.onboarding.Status.OrganizationRef.Name
	user := p.onboarding.Status.Submission.SubmittedBy.Name
	key := types.NamespacedName{Namespace: resourcemanagerv1alpha1.OrganizationNamespace(organization), Name: MembershipName(user)}
	owner := resourcemanagerv1alpha1.RoleReference{Name: r.OwnerRole, Namespace: r.OwnerRoleNamespace}

	membership := &resourcemanagerv1alpha1.OrganizationMembership{}
	switch err := r.APIReader.Get(ctx, key, membership); {
	case apierrors.IsNotFound(err):
		labels, annotations := provenance(p.onboarding)
		membership = &resourcemanagerv1alpha1.OrganizationMembership{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: labels, Annotations: annotations},
			Spec: resourcemanagerv1alpha1.OrganizationMembershipSpec{
				OrganizationRef: resourcemanagerv1alpha1.OrganizationReference{Name: organization},
				UserRef:         resourcemanagerv1alpha1.MemberReference{Name: user},
				Roles:           []resourcemanagerv1alpha1.RoleReference{owner},
			},
		}
		if err := r.Client.Create(ctx, membership); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("OrganizationMembership %s was created meanwhile; checking it again: %w", key.Name, err)
			}
			return p.failed(crmv1alpha1.ConditionAdministratorReady, fmt.Sprintf("OrganizationMembership %s", key.Name), err)
		}
		log.FromContext(ctx).Info("made the submitter the organization's administrator", "membership", key.Name)
	case err != nil:
		return fmt.Errorf("reading OrganizationMembership %s: %w", key.Name, err)
	case !hasRole(membership.Spec.Roles, owner):
		membership.Spec.Roles = append(membership.Spec.Roles, owner)
		if err := r.Client.Update(ctx, membership); err != nil {
			return p.failed(crmv1alpha1.ConditionAdministratorReady, fmt.Sprintf("OrganizationMembership %s", key.Name), err)
		}
	}

	p.set(crmv1alpha1.ConditionAdministratorReady, metav1.ConditionTrue, crmv1alpha1.ReasonReady,
		fmt.Sprintf("User %s is an administrator of organization %s.", user, organization))
	return nil
}

func hasRole(roles []resourcemanagerv1alpha1.RoleReference, role resourcemanagerv1alpha1.RoleReference) bool {
	for _, r := range roles {
		if r.Name == role.Name && r.Namespace == role.Namespace {
			return true
		}
	}
	return false
}

// reconcileBillingAccount applies the onboarding's BillingAccount and is
// ready once Billing has set it up.
func (r *OnboardingReconciler) reconcileBillingAccount(ctx context.Context, p *provisioning) (bool, error) {
	organization := p.onboarding.Status.OrganizationRef.Name
	key := types.NamespacedName{Namespace: resourcemanagerv1alpha1.OrganizationNamespace(organization), Name: BillingAccountName(p.onboarding)}

	account := &billingv1alpha1.BillingAccount{}
	if free, err := r.getProvisioned(ctx, p, crmv1alpha1.ConditionBillingAccountReady, "BillingAccount", key, account); !free {
		return false, err
	}

	if err := r.Client.Apply(ctx, billingAccountApply(p.onboarding, organization, p.submission), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return false, p.failed(crmv1alpha1.ConditionBillingAccountReady, fmt.Sprintf("BillingAccount %s", key.Name), err)
	}
	p.onboarding.Status.BillingAccountRef = &crmv1alpha1.BillingAccountReference{Name: key.Name}

	if account.Status.Phase != billingv1alpha1.BillingAccountPhaseReady {
		p.set(crmv1alpha1.ConditionBillingAccountReady, metav1.ConditionFalse, crmv1alpha1.ReasonAccountProvisioning,
			fmt.Sprintf("Billing is setting up BillingAccount %s.", key.Name))
		return false, nil
	}

	p.account = account
	p.set(crmv1alpha1.ConditionBillingAccountReady, metav1.ConditionTrue, crmv1alpha1.ReasonReady,
		fmt.Sprintf("BillingAccount %s is set up in %s.", key.Name, account.Spec.CurrencyCode))
	return true, nil
}

// reconcileBillingArrangement applies the Invoice BillingArrangement and is
// ready once Billing has put it in effect on the billing account. Without a
// staff User who authorized invoicing, CRM grants no invoice terms.
func (r *OnboardingReconciler) reconcileBillingArrangement(ctx context.Context, p *provisioning) (bool, error) {
	if p.submission.Status.Terms.InvoiceAuthorization == nil {
		p.set(crmv1alpha1.ConditionBillingArrangementReady, metav1.ConditionFalse, crmv1alpha1.ReasonInvoiceNotAuthorized,
			"No staff User authorized Invoice billing for this onboarding, so CRM grants no invoice terms.")
		return false, errors.New("invoice billing was not authorized")
	}

	key := types.NamespacedName{Namespace: p.account.Namespace, Name: BillingArrangementName(p.onboarding)}
	if free, err := r.getProvisioned(ctx, p, crmv1alpha1.ConditionBillingArrangementReady, "BillingArrangement", key, &billingv1alpha1.BillingArrangement{}); !free {
		return false, err
	}

	if err := r.Client.Apply(ctx, billingArrangementApply(p.onboarding, p.onboarding.Status.OrganizationRef.Name, p.submission), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return false, p.failed(crmv1alpha1.ConditionBillingArrangementReady, fmt.Sprintf("BillingArrangement %s", key.Name), err)
	}

	inEffect := p.account.Status.PaymentArrangement
	if inEffect == nil || inEffect.Name != key.Name || inEffect.Type != billingv1alpha1.BillingArrangementTypeInvoice {
		p.set(crmv1alpha1.ConditionBillingArrangementReady, metav1.ConditionFalse, crmv1alpha1.ReasonArrangementNotActive,
			fmt.Sprintf("Waiting for Billing to put BillingArrangement %s in effect on BillingAccount %s.", key.Name, p.account.Name))
		return false, nil
	}

	p.set(crmv1alpha1.ConditionBillingArrangementReady, metav1.ConditionTrue, crmv1alpha1.ReasonArrangementActive,
		fmt.Sprintf("BillingArrangement %s is in effect on BillingAccount %s.", key.Name, p.account.Name))
	return true, nil
}

// getProvisioned reads the resource at key into obj, straight from the API
// server: the cache only holds what CRM provisioned, so it can't tell a free
// name from one someone else took. The name is free if nothing has it or
// this onboarding provisioned what does. If something else has it, CRM
// leaves it untouched, reports ObjectExists, and looks again later.
func (r *OnboardingReconciler) getProvisioned(ctx context.Context, p *provisioning, condition, kind string, key types.NamespacedName, obj client.Object) (bool, error) {
	switch err := r.APIReader.Get(ctx, key, obj); {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading %s %s: %w", kind, key.Name, err)
	case !provisionedBy(obj, p.onboarding):
		p.set(condition, metav1.ConditionFalse, crmv1alpha1.ReasonObjectExists,
			fmt.Sprintf("%s %s already exists and wasn't created by this onboarding; CRM leaves it untouched. Remove it or set it apart to continue.", kind, key.Name))
		p.recheckAfter = objectExistsRecheck
		return false, nil
	}
	return true, nil
}

// invoice reports whether the customer pays by invoice. Without the
// submission, CRM can't tell, and takes it as Card.
func (p *provisioning) invoice() bool {
	return p.submission != nil &&
		p.submission.Status.Terms.Billing.PaymentArrangement == crmv1alpha1.PaymentArrangementInvoice
}

// result is what a pass that stopped early returns.
func (p *provisioning) result() ctrl.Result {
	return ctrl.Result{RequeueAfter: p.recheckAfter}
}

func (p *provisioning) set(condition string, status metav1.ConditionStatus, reason, message string) {
	setOnboardingCondition(p.onboarding, condition, status, reason, message)
}

// failed reports a refused write on the step's condition and returns it as
// an error, so it is retried.
func (p *provisioning) failed(condition, what string, err error) error {
	p.set(condition, metav1.ConditionFalse, crmv1alpha1.ReasonApplyFailed, fmt.Sprintf("Applying %s failed: %v", what, err))
	return fmt.Errorf("applying %s: %w", what, err)
}

// waitFor marks the steps after the one that stopped as waiting for it.
func (p *provisioning) waitFor(stopped string) {
	switch stopped {
	case crmv1alpha1.ConditionOrganizationReady:
		p.waiting(crmv1alpha1.ConditionAdministratorReady, crmv1alpha1.ReasonWaitingForOrganization, "Waiting for the organization.")
		p.waiting(crmv1alpha1.ConditionBillingAccountReady, crmv1alpha1.ReasonWaitingForOrganization, "Waiting for the organization.")
		p.waitForAccount()
	case crmv1alpha1.ConditionBillingAccountReady:
		p.waitForAccount()
	case crmv1alpha1.ConditionBillingArrangementReady:
		p.waiting(crmv1alpha1.ConditionPaymentReady, crmv1alpha1.ReasonArrangementNotActive, "Waiting for the Invoice BillingArrangement to take effect.")
	}
}

// waitForAccount marks the steps that need the billing account as waiting
// for it. A Card onboarding has no billing arrangement.
func (p *provisioning) waitForAccount() {
	if p.invoice() {
		p.waiting(crmv1alpha1.ConditionBillingArrangementReady, crmv1alpha1.ReasonWaitingForAccount, "Waiting for the billing account.")
	} else {
		apimeta.RemoveStatusCondition(&p.onboarding.Status.Conditions, crmv1alpha1.ConditionBillingArrangementReady)
	}
	p.waiting(crmv1alpha1.ConditionPaymentReady, crmv1alpha1.ReasonWaitingForAccount, "Waiting for the billing account.")
}

func (p *provisioning) waiting(condition, reason, message string) {
	p.set(condition, metav1.ConditionFalse, reason, message)
}

// syncPaymentReady mirrors Billing's PaymentReady on the billing account. For
// Invoice, it runs only once the onboarding's own arrangement is in effect,
// so an unrelated card isn't taken as proof invoicing was granted.
func (p *provisioning) syncPaymentReady() {
	billing := apimeta.FindStatusCondition(p.account.Status.Conditions, billingv1alpha1.BillingAccountConditionPaymentReady)
	if billing == nil || billing.Reason == "" {
		p.set(crmv1alpha1.ConditionPaymentReady, metav1.ConditionUnknown, crmv1alpha1.ReasonWaitingForBilling,
			fmt.Sprintf("Billing hasn't reported whether BillingAccount %s can pay yet.", p.account.Name))
		return
	}
	p.set(crmv1alpha1.ConditionPaymentReady, billing.Status, billing.Reason, billing.Message)
}

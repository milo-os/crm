// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Onboarding provisioning condition types and reasons. Each condition reports
// one resource CRM provisions from the submission.
const (
	// ConditionOrganizationReady is True once the organization exists with
	// the submission's details and is linked to the Company.
	ConditionOrganizationReady = "OrganizationReady"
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

	ReasonReady                  = "Ready"
	ReasonObjectExists           = "ObjectExists"
	ReasonApplyFailed            = "ApplyFailed"
	ReasonSubmissionMissing      = "SubmissionMissing"
	ReasonInvoiceNotAuthorized   = "InvoiceNotAuthorized"
	ReasonWaitingForOrganization = "WaitingForOrganization"
	ReasonWaitingForAccount      = "WaitingForBillingAccount"
	ReasonAccountProvisioning    = "Provisioning"
	ReasonArrangementActive      = "Active"
	ReasonArrangementNotActive   = "ArrangementNotActive"
	ReasonWaitingForBilling      = "WaitingForBilling"
)

// objectExistsRecheck is how often CRM looks again at a name taken by a
// resource it didn't provision. It can't watch for staff resolving it: the
// cache only holds what CRM provisioned.
const objectExistsRecheck = 5 * time.Minute

// ProvisioningReconciler sets up what a submitted onboarding's submission
// describes: the organization, linked to the Company; its billing account;
// and, for Invoice, the BillingArrangement that grants invoicing. It reports
// each in a condition on the onboarding, and records the organization and
// billing account in its status.
//
// Once the organization exists, it also makes the submitter the
// organization's first administrator. When everything is ready, including
// the submitter's platform access, which the PlatformAccessReconciler
// approves, it ends the customer's access to their submission and moves the
// onboarding to Complete. Then it emails the Opportunity owner, once.
//
// It runs while the onboarding is Completing, and stops once it completes:
// from then on the customer owns their organization and billing settings.
// Every resource has a name derived from the onboarding's UID, so a retry or
// restart finds what it created; it carries the onboarding's UID as a label,
// and a resource with that name but another UID is left untouched. CRM never
// owns or deletes what it provisions.
type ProvisioningReconciler struct {
	Client client.Client
	// APIReader reads from the API server what the cache doesn't hold: a
	// provisioned resource's name taken by one CRM didn't provision (the
	// cache only holds CRM's), and the submitter's OrganizationMembership,
	// which CRM doesn't cache. Everything else is read from the cache.
	APIReader client.Reader
	// OwnerRole and OwnerRoleNamespace are Milo's organization owner role,
	// which makes the submitter the organization's administrator.
	OwnerRole          string
	OwnerRoleNamespace string
	// AccessNamespace is where customers' PolicyBindings live; completion
	// deletes the submitter's.
	AccessNamespace string
	// EmailNamespace and CompletionEmailTemplate are where the Opportunity
	// owner's completion Email is created, and its template.
	EmailNamespace          string
	CompletionEmailTemplate string
	// StaffPortalURL is the staff portal's base URL; the completion email
	// links to the organization there.
	StaffPortalURL string
	// OrganizationClient builds a client for an organization's control
	// plane. The BillingAccount and BillingArrangement are written through
	// it, as the portals write them: Milo's quota admission charges the
	// account to the organization the request is made in. Nil means Client,
	// for tests.
	OrganizationClient func(organization string) (client.Client, error)
	// now is the clock; nil means time.Now.
	now func() time.Time
}

func (r *ProvisioningReconciler) organizationClient(organization string) (client.Client, error) {
	if r.OrganizationClient == nil {
		return r.Client, nil
	}
	return r.OrganizationClient(organization)
}

func (r *ProvisioningReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardingsubmissions,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=companies,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizations,verbs=get;list;watch;create;patch;provision
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts;billingarrangements,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizationmemberships,verbs=get;create;update
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=platformaccesses,verbs=get;list;watch
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=policybindings,verbs=delete
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=users,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations;opportunities,verbs=get;list;watch
// +kubebuilder:rbac:groups=notification.miloapis.com,resources=emails,verbs=get;list;watch;create

// Reconcile returns every failure as an error, so it is retried with
// backoff; see "Reconcile errors" in CLAUDE.md.
func (r *ProvisioningReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	if err := r.Client.Get(ctx, req.NamespacedName, onboarding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !onboarding.DeletionTimestamp.IsZero() || onboarding.Status.Submission == nil {
		return ctrl.Result{}, nil
	}

	before := onboarding.Status.DeepCopy()
	var result ctrl.Result
	var err error
	switch onboarding.Status.Phase {
	case crmv1alpha1.OnboardingPhaseCompleting:
		result, err = r.provision(ctx, onboarding)
	case crmv1alpha1.OnboardingPhaseComplete:
		if !apimeta.IsStatusConditionTrue(onboarding.Status.Conditions, ConditionOwnerNotified) {
			err = r.notifyOwner(ctx, onboarding)
		}
	default:
		return ctrl.Result{}, nil
	}
	if !equality.Semantic.DeepEqual(before, &onboarding.Status) {
		if updateErr := r.Client.Status().Update(ctx, onboarding); updateErr != nil {
			return ctrl.Result{}, errors.Join(err, fmt.Errorf("updating onboarding status: %w", updateErr))
		}
	}
	return result, err
}

// provision runs each step in order, recording its condition on the
// onboarding. A step that can't finish stops the ones after it, which wait.
func (r *ProvisioningReconciler) provision(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) (ctrl.Result, error) {
	p := &provisioning{onboarding: onboarding}

	submission := &crmv1alpha1.OnboardingSubmission{}
	err := r.Client.Get(ctx, types.NamespacedName{Name: onboarding.Status.Submission.SubmissionRef.Name}, submission)
	switch {
	case apierrors.IsNotFound(err) || (err == nil && submission.Status.Terms == nil):
		// CRM keeps a submitted submission and its terms; without them
		// there is nothing to provision from.
		p.set(ConditionOrganizationReady, metav1.ConditionFalse, ReasonSubmissionMissing,
			fmt.Sprintf("Submission %s or its terms are missing; CRM can't provision without them.", onboarding.Status.Submission.SubmissionRef.Name))
		p.waitFor(ConditionOrganizationReady)
		return ctrl.Result{}, fmt.Errorf("submission %s or its terms are missing", onboarding.Status.Submission.SubmissionRef.Name)
	case err != nil:
		return ctrl.Result{}, fmt.Errorf("reading submission: %w", err)
	}
	p.submission = submission

	// The submitter's platform access doesn't depend on anything CRM
	// provisions; it is reported on every pass.
	if err := r.platformAccess(ctx, p); err != nil {
		return ctrl.Result{}, err
	}

	if done, result, err := r.organization(ctx, p); !done {
		p.waitFor(ConditionOrganizationReady)
		return result, err
	}
	// The administrator only needs the organization, and doesn't hold up
	// billing: a Card customer needs it to add their payment method.
	if err := r.administrator(ctx, p); err != nil {
		return ctrl.Result{}, err
	}
	account, done, result, err := r.billingAccount(ctx, p)
	if !done {
		p.waitFor(ConditionBillingAccountReady)
		return result, err
	}
	arrangementActive := true
	if p.invoice() {
		arrangementActive, done, result, err = r.billingArrangement(ctx, p, account)
		if !done {
			p.waitFor(ConditionBillingArrangementReady)
			return result, err
		}
	} else {
		apimeta.RemoveStatusCondition(&onboarding.Status.Conditions, ConditionBillingArrangementReady)
	}
	p.payment(account, arrangementActive)

	if p.readyToComplete() {
		return ctrl.Result{}, r.complete(ctx, p, r.clock())
	}
	return ctrl.Result{}, nil
}

// organization applies the onboarding's organization, links it to the
// Company, and records it in status. It reports whether it is done.
func (r *ProvisioningReconciler) organization(ctx context.Context, p *provisioning) (bool, ctrl.Result, error) {
	name := OrganizationName(p.onboarding)
	existing := &resourcemanagerv1alpha1.Organization{}
	if result, ok, err := r.checkName(ctx, p, ConditionOrganizationReady, "Organization", types.NamespacedName{Name: name}, existing); !ok {
		return false, result, err
	}

	org, err := organizationApply(p.onboarding, p.submission)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if err := r.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(org), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return false, ctrl.Result{}, p.failed(ConditionOrganizationReady, fmt.Sprintf("Organization %s", name), err)
	}

	// The onboarding's status can only name an organization its Company
	// links, so the link comes first.
	company := p.submission.Status.Terms.CompanyRef.Name
	if err := r.linkCompany(ctx, company, name); err != nil {
		return false, ctrl.Result{}, p.failed(ConditionOrganizationReady, fmt.Sprintf("linking organization %s to Company %s", name, company), err)
	}

	p.onboarding.Status.OrganizationRef = &crmv1alpha1.OrganizationReference{Name: name}
	p.set(ConditionOrganizationReady, metav1.ConditionTrue, ReasonReady,
		fmt.Sprintf("Organization %s is set up and linked to Company %s.", name, company))
	return true, ctrl.Result{}, nil
}

// linkCompany adds the organization to the Company's organizationRefs, unless
// it is there already. The update carries the Company's resourceVersion, so a
// concurrent staff edit is retried, never overwritten.
func (r *ProvisioningReconciler) linkCompany(ctx context.Context, companyName, organization string) error {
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

// billingAccount applies the onboarding's billing account in its
// organization's namespace and records it in status. It returns the account
// as Billing last reported it, and whether it is done.
func (r *ProvisioningReconciler) billingAccount(ctx context.Context, p *provisioning) (*billingv1alpha1.BillingAccount, bool, ctrl.Result, error) {
	organization := p.onboarding.Status.OrganizationRef.Name
	key := types.NamespacedName{Namespace: resourcemanagerv1alpha1.OrganizationNamespace(organization), Name: BillingAccountName(p.onboarding)}
	account := &billingv1alpha1.BillingAccount{}
	if result, ok, err := r.checkName(ctx, p, ConditionBillingAccountReady, "BillingAccount", key, account); !ok {
		return nil, false, result, err
	}

	writer, err := r.organizationClient(organization)
	if err != nil {
		return nil, false, ctrl.Result{}, p.failed(ConditionBillingAccountReady, fmt.Sprintf("BillingAccount %s", key.Name), err)
	}
	if err := writer.Apply(ctx, billingAccountApply(p.onboarding, organization, p.submission), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return nil, false, ctrl.Result{}, p.failed(ConditionBillingAccountReady, fmt.Sprintf("BillingAccount %s", key.Name), err)
	}
	p.onboarding.Status.BillingAccountRef = &crmv1alpha1.BillingAccountReference{Name: key.Name}

	// Billing sets the account up after it is created; its watch brings CRM
	// back when the phase changes.
	if account.Status.Phase != billingv1alpha1.BillingAccountPhaseReady {
		p.set(ConditionBillingAccountReady, metav1.ConditionFalse, ReasonAccountProvisioning,
			fmt.Sprintf("Billing is setting up BillingAccount %s.", key.Name))
		return nil, false, ctrl.Result{}, nil
	}
	p.set(ConditionBillingAccountReady, metav1.ConditionTrue, ReasonReady,
		fmt.Sprintf("BillingAccount %s is set up in %s.", key.Name, account.Spec.CurrencyCode))
	return account, true, ctrl.Result{}, nil
}

// billingArrangement applies the Invoice BillingArrangement for the
// onboarding's billing account. It reports whether Billing has put this
// arrangement in effect on the account (a scheduled one doesn't count), and
// whether the step is done.
func (r *ProvisioningReconciler) billingArrangement(ctx context.Context, p *provisioning, account *billingv1alpha1.BillingAccount) (bool, bool, ctrl.Result, error) {
	// Invoice terms are only granted with the staff authorization CRM
	// recorded when the onboarding was sent; a customer can't create it.
	if p.submission.Status.Terms.InvoiceAuthorization == nil {
		p.set(ConditionBillingArrangementReady, metav1.ConditionFalse, ReasonInvoiceNotAuthorized,
			"No staff User authorized Invoice billing for this onboarding, so CRM grants no invoice terms.")
		return false, false, ctrl.Result{}, errors.New("invoice billing was not authorized")
	}

	key := types.NamespacedName{Namespace: account.Namespace, Name: BillingArrangementName(p.onboarding)}
	if result, ok, err := r.checkName(ctx, p, ConditionBillingArrangementReady, "BillingArrangement", key, &billingv1alpha1.BillingArrangement{}); !ok {
		return false, false, result, err
	}
	organization := p.onboarding.Status.OrganizationRef.Name
	writer, err := r.organizationClient(organization)
	if err != nil {
		return false, false, ctrl.Result{}, p.failed(ConditionBillingArrangementReady, fmt.Sprintf("BillingArrangement %s", key.Name), err)
	}
	if err := writer.Apply(ctx, billingArrangementApply(p.onboarding, organization, p.submission), client.FieldOwner(provisioningFieldManager), client.ForceOwnership); err != nil {
		return false, false, ctrl.Result{}, p.failed(ConditionBillingArrangementReady, fmt.Sprintf("BillingArrangement %s", key.Name), err)
	}

	// Billing publishes the arrangement in effect on the account; only this
	// one proves invoicing was granted.
	if current := account.Status.PaymentArrangement; current == nil ||
		current.Name != key.Name || current.Type != billingv1alpha1.BillingArrangementTypeInvoice {
		p.set(ConditionBillingArrangementReady, metav1.ConditionFalse, ReasonArrangementNotActive,
			fmt.Sprintf("Waiting for Billing to put BillingArrangement %s in effect on BillingAccount %s.", key.Name, account.Name))
		return false, true, ctrl.Result{}, nil
	}
	p.set(ConditionBillingArrangementReady, metav1.ConditionTrue, ReasonArrangementActive,
		fmt.Sprintf("BillingArrangement %s is in effect on BillingAccount %s.", key.Name, account.Name))
	return true, true, ctrl.Result{}, nil
}

// checkName reads the resource with a provisioned resource's name into obj.
// A missing resource is fine; one this onboarding didn't provision is left
// untouched and reported, and ok is false.
func (r *ProvisioningReconciler) checkName(ctx context.Context, p *provisioning, condition, kind string, key types.NamespacedName, obj client.Object) (ctrl.Result, bool, error) {
	err := r.APIReader.Get(ctx, key, obj)
	switch {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, true, nil
	case err != nil:
		return ctrl.Result{}, false, fmt.Errorf("reading %s %s: %w", kind, key.Name, err)
	case !provisionedBy(obj, p.onboarding):
		p.set(condition, metav1.ConditionFalse, ReasonObjectExists,
			fmt.Sprintf("%s %s already exists and wasn't created by this onboarding; CRM leaves it untouched. Remove it or set it apart to continue.", kind, key.Name))
		return ctrl.Result{RequeueAfter: objectExistsRecheck}, false, nil
	}
	return ctrl.Result{}, true, nil
}

// SetupWithManager registers the controller. It reconciles an onboarding
// when it changes, when Milo or Billing change something it provisioned, when
// the submitter's PlatformAccess changes, or when the completion Email's
// delivery does. The PlatformAccess index is the PlatformAccessReconciler's.
func (r *ProvisioningReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("provisioning").
		For(&crmv1alpha1.OrganizationOnboarding{}).
		Watches(&resourcemanagerv1alpha1.Organization{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&billingv1alpha1.BillingAccount{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&billingv1alpha1.BillingArrangement{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&iamv1alpha1.PlatformAccess{}, handler.EnqueueRequestsFromMapFunc(onboardingsOfPlatformAccess(mgr.GetClient()))).
		Watches(&notificationv1alpha1.Email{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Complete(r)
}

// ProvisionedCacheOptions limits the manager's cache of organizations,
// billing accounts, and billing arrangements to those CRM provisioned, so it
// doesn't hold every one on the platform.
func ProvisionedCacheOptions() map[client.Object]cache.ByObject {
	selector := labels.SelectorFromSet(labels.Set{managedByLabel: managedByValue})
	return map[client.Object]cache.ByObject{
		&resourcemanagerv1alpha1.Organization{}: {Label: selector},
		&billingv1alpha1.BillingAccount{}:       {Label: selector},
		&billingv1alpha1.BillingArrangement{}:   {Label: selector},
	}
}

// provisioning is one pass over a submitted onboarding.
type provisioning struct {
	onboarding *crmv1alpha1.OrganizationOnboarding
	submission *crmv1alpha1.OnboardingSubmission
}

func (p *provisioning) invoice() bool {
	return p.submission.Status.Terms.Billing.PaymentArrangement == crmv1alpha1.PaymentArrangementInvoice
}

func (p *provisioning) set(condition string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&p.onboarding.Status.Conditions, metav1.Condition{
		Type:               condition,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: p.onboarding.Generation,
	})
}

// failed reports a refused write on condition and returns the error, so it
// is retried with backoff: even a write the API server finds invalid may
// succeed once what it checks against changes.
func (p *provisioning) failed(condition, what string, err error) error {
	p.set(condition, metav1.ConditionFalse, ReasonApplyFailed, fmt.Sprintf("Applying %s failed: %v", what, err))
	return fmt.Errorf("applying %s: %w", what, err)
}

// waitFor marks every step after the one that stopped as waiting for it.
func (p *provisioning) waitFor(stopped string) {
	steps := []struct{ condition, reason, message string }{
		{ConditionOrganizationReady, "", ""},
		{ConditionAdministratorReady, ReasonWaitingForOrganization, "Waiting for the organization."},
		{ConditionBillingAccountReady, ReasonWaitingForOrganization, "Waiting for the organization."},
		{ConditionBillingArrangementReady, ReasonWaitingForAccount, "Waiting for the billing account."},
		{ConditionPaymentReady, ReasonWaitingForAccount, "Waiting for the billing account."},
	}
	after := false
	for _, step := range steps {
		if after {
			if step.condition == ConditionBillingArrangementReady && (p.submission == nil || !p.invoice()) {
				apimeta.RemoveStatusCondition(&p.onboarding.Status.Conditions, step.condition)
				continue
			}
			reason, message := step.reason, step.message
			if stopped == ConditionBillingArrangementReady && step.condition == ConditionPaymentReady {
				reason, message = ReasonArrangementNotActive, "Waiting for the Invoice BillingArrangement."
			}
			p.set(step.condition, metav1.ConditionFalse, reason, message)
		}
		after = after || step.condition == stopped
	}
}

// payment mirrors Billing's PaymentReady on the onboarding's billing account.
// For Invoice, the onboarding's own arrangement must be in effect too, so an
// unrelated card isn't taken as proof invoicing was granted.
func (p *provisioning) payment(account *billingv1alpha1.BillingAccount, arrangementActive bool) {
	if !arrangementActive {
		p.set(ConditionPaymentReady, metav1.ConditionFalse, ReasonArrangementNotActive, "Waiting for the Invoice BillingArrangement to take effect.")
		return
	}
	billing := apimeta.FindStatusCondition(account.Status.Conditions, billingv1alpha1.BillingAccountConditionPaymentReady)
	if billing == nil || billing.Reason == "" {
		p.set(ConditionPaymentReady, metav1.ConditionUnknown, ReasonWaitingForBilling,
			fmt.Sprintf("Billing hasn't reported whether BillingAccount %s can pay yet.", account.Name))
		return
	}
	p.set(ConditionPaymentReady, billing.Status, billing.Reason, billing.Message)
}

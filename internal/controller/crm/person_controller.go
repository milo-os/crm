// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/finalizer"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// PersonReconciler deletes a deleted Person's invitations (and any customer
// PolicyBindings for those invitations). An invitation is owned by its
// onboarding, not its Person, because the garbage collector only deletes a
// record once all its owners are gone; so CRM deletes them itself, with a
// finalizer on the Person.
type PersonReconciler struct {
	Client client.Client
	// APIReader lists invitations from the API server, not the cache, so an
	// invitation created a moment ago is never missed.
	APIReader client.Reader
	// AccessNamespace is where customers' PolicyBindings live.
	AccessNamespace string

	// Finalizers adds CRM's finalizers to every Person and runs them when the
	// Person is deleted. SetupWithManager registers them.
	Finalizers finalizer.Finalizers
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people/finalizers,verbs=update
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations,verbs=list;delete
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=policybindings,verbs=delete

// Reconcile adds the finalizers to a Person, or runs them when the Person is
// deleted. It returns every failure as an error, so it is retried with
// backoff; see "Reconcile errors" in CLAUDE.md.
func (r *PersonReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	person := &crmv1alpha1.Person{}
	if err := r.Client.Get(ctx, req.NamespacedName, person); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	result, err := r.Finalizers.Finalize(ctx, person)
	if err != nil {
		return ctrl.Result{}, err
	}
	if result.Updated {
		if err := r.Client.Update(ctx, person); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating finalizers of %s: %w", person.Name, err)
		}
	}
	return ctrl.Result{}, nil
}

// registerFinalizers registers the finalizers CRM runs on a deleted Person.
func (r *PersonReconciler) registerFinalizers() error {
	r.Finalizers = finalizer.NewFinalizers()
	if err := r.Finalizers.Register(crmv1alpha1.PersonInvitationsFinalizer, &invitationsFinalizer{
		Client:          r.Client,
		APIReader:       r.APIReader,
		AccessNamespace: r.AccessNamespace,
	}); err != nil {
		return fmt.Errorf("registering the invitations finalizer: %w", err)
	}
	return nil
}

// SetupWithManager registers the finalizers and the controller.
func (r *PersonReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := r.registerFinalizers(); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("person").
		For(&crmv1alpha1.Person{}).
		Complete(r)
}

// invitationsFinalizer deletes a deleted Person's invitations and their
// PolicyBindings. Once it succeeds, the finalizer is removed and the Person
// can go; if a delete fails, the finalizer stays and the next reconcile tries
// again.
type invitationsFinalizer struct {
	Client          client.Client
	APIReader       client.Reader
	AccessNamespace string
}

var _ finalizer.Finalizer = &invitationsFinalizer{}

func (f *invitationsFinalizer) Finalize(ctx context.Context, obj client.Object) (finalizer.Result, error) {
	list := &crmv1alpha1.OnboardingInvitationList{}
	if err := f.APIReader.List(ctx, list, client.MatchingFields{personRefField: obj.GetName()}); err != nil {
		return finalizer.Result{}, fmt.Errorf("listing invitations of %s: %w", obj.GetName(), err)
	}
	for i := range list.Items {
		invitation := &list.Items[i]
		if f.AccessNamespace != "" {
			binding := &iamv1alpha1.PolicyBinding{ObjectMeta: metav1.ObjectMeta{
				Name:      BindingName(invitation),
				Namespace: f.AccessNamespace,
			}}
			if err := f.Client.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
				return finalizer.Result{}, fmt.Errorf("deleting PolicyBinding %s: %w", binding.Name, err)
			}
		}
		if err := f.Client.Delete(ctx, invitation); err != nil && !apierrors.IsNotFound(err) {
			return finalizer.Result{}, fmt.Errorf("deleting invitation %s: %w", invitation.Name, err)
		}
		log.FromContext(ctx).Info("deleted a deleted Person's invitation", "invitation", invitation.Name)
	}
	return finalizer.Result{}, nil
}

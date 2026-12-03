#!/bin/sh
# Stands in for Milo and Billing, which don't run in kind, and checks what
# CRM set up to complete the e2e-completion onboarding. The organization is
# org-<onboarding uid>, in namespace organization-org-<uid>; the customer's
# membership is member-e2e-erlich there.
#
# Usage:
#   completed.sh namespace       Create the organization's namespace, as
#                                Milo's organization webhook does.
#   completed.sh billing-ready   Set the billing account Ready with an active
#                                payment method, as Billing does.
#   completed.sh access <state>  Set the customer's PlatformAccess state, as
#                                the fraud system or an admin does.
#   completed.sh check           Check the membership, that the customer's
#                                PolicyBinding is gone, and the owner's Email.
#   completed.sh delivered       Report the owner's Email delivered.
#   completed.sh cleanup         Delete what isn't owned by the onboarding.
set -eu

command="$1"
uid=$(kubectl get organizationonboarding e2e-completion -o jsonpath='{.metadata.uid}')
org="org-$uid"
namespace="organization-$org"
account="onboarding-$uid"
membership="member-e2e-erlich"
email="crm-onboarding-completed-$uid"

failed=0
check() {
  if [ "$2" != "$3" ]; then
    echo "e2e-completion: $1 is '$2', want '$3'" >&2
    failed=1
  fi
}

case "$command" in
namespace)
  kubectl create namespace "$namespace" --dry-run=client -o yaml | kubectl apply -f -
  ;;
billing-ready)
  kubectl patch billingaccount "$account" -n "$namespace" --subresource=status --type=merge \
    -p '{"status":{"phase":"Ready","conditions":[{"type":"PaymentReady","status":"True","reason":"PaymentMethodReady","message":"The default payment method is active.","lastTransitionTime":"2026-01-01T00:00:00Z"}]}}'
  ;;
access)
  kubectl patch platformaccess e2e-erlich --type=merge -p "{\"spec\":{\"state\":\"$2\",\"reason\":\"Set by the e2e test\"}}"
  ;;
check)
  check "membership" \
    "$(kubectl get organizationmembership "$membership" -n "$namespace" -o jsonpath='{.spec.organizationRef.name}/{.spec.userRef.name}/{.spec.roles[*].name}/{.spec.roles[*].namespace}')" \
    "$org/e2e-erlich/owner/datum-cloud"
  check "membership labels" \
    "$(kubectl get organizationmembership "$membership" -n "$namespace" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by} {.metadata.labels.crm\.miloapis\.com/organization-onboarding-uid}')" \
    "crm.miloapis.com $uid"
  invitation=$(kubectl get onboardinginvitation e2e-completion-erlich -o jsonpath='{.metadata.uid}')
  check "customer PolicyBindings" "$(kubectl get policybinding "crm-onboarding-$invitation" -n milo-system --ignore-not-found -o name)" ""
  check "owner Email" \
    "$(kubectl get email "$email" -n milo-system -o jsonpath='{.spec.templateRef.name}/{.spec.recipient.userRef.name}')" \
    "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate/e2e-completion-owner"
  check "owner Email variables" \
    "$(kubectl get email "$email" -n milo-system -o jsonpath='{range .spec.variables[*]}{.name}={.value};{end}')" \
    "RecipientName=Monica;CompanyName=Bachmanity;OrganizationDisplayName=Bachmanity;SubmitterName=Erlich Bachman;OrganizationURL=https://staff.datum.net/customers/organizations/$org;"
  ;;
delivered)
  kubectl patch email "$email" -n milo-system --subresource=status --type=merge \
    -p '{"status":{"conditions":[{"type":"Delivered","status":"True","reason":"Delivered","message":"Delivered to the owner.","lastTransitionTime":"2026-01-01T00:00:00Z"}]}}'
  ;;
cleanup)
  kubectl delete email "$email" -n milo-system --ignore-not-found
  kubectl delete organizationmemberships,billingaccounts -n "$namespace" -l "crm.miloapis.com/organization-onboarding-uid=$uid" --ignore-not-found
  kubectl delete organization "$org" --ignore-not-found
  kubectl delete namespace "$namespace" --ignore-not-found --wait=false
  kubectl delete platformaccess e2e-erlich --ignore-not-found
  ;;
*)
  echo "unknown command $command" >&2
  exit 2
  ;;
esac

exit "$failed"

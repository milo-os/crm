#!/bin/sh
# Works with what CRM provisions for an onboarding. Names derive from the
# onboarding's UID: the organization org-<uid>, its namespace
# organization-org-<uid>, and the billing account and arrangement
# onboarding-<uid>.
#
# Usage:
#   provisioned.sh namespace <onboarding>
#       Create the organization's namespace, as Milo's organization webhook
#       does; it doesn't run in kind.
#   provisioned.sh check <onboarding> [arrangement]
#       Check every field CRM sets on the organization and billing account,
#       and that it created exactly one of each. With arrangement, check the
#       Invoice arrangement too and that there is exactly one; without it,
#       check there is none: CRM creates it only once Billing has set the
#       account up.
#   provisioned.sh billing <onboarding> <status-json>
#       Set the billing account's status, as Billing would.
#   provisioned.sh cleanup <onboarding>
#       Delete what CRM provisioned; it isn't owned by the onboarding.
set -eu

command="$1"
onboarding="$2"
uid=$(kubectl get organizationonboarding "$onboarding" -o jsonpath='{.metadata.uid}')
org="org-$uid"
namespace="organization-$org"
billing="onboarding-$uid"

failed=0
check() {
  if [ "$2" != "$3" ]; then
    echo "$onboarding: $1 is '$2', want '$3'" >&2
    failed=1
  fi
}

provenance() {
  check "$1 labels" "$(kubectl get "$@" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by} {.metadata.labels.crm\.miloapis\.com/organization-onboarding-uid}')" "crm.miloapis.com $uid"
  check "$1 onboarding annotation" "$(kubectl get "$@" -o jsonpath='{.metadata.annotations.crm\.miloapis\.com/onboarding}')" "$onboarding"
  check "$1 owners" "$(kubectl get "$@" -o jsonpath='{.metadata.ownerReferences}')" ""
}

count() {
  kubectl get "$@" -A -l "crm.miloapis.com/organization-onboarding-uid=$uid" -o name | wc -l | tr -d '[:space:]'
}

case "$command" in
namespace)
  kubectl create namespace "$namespace" --dry-run=client -o yaml | kubectl apply -f -
  ;;
check)
  arrangement="${3:-}"
  check "status.organizationRef" "$(kubectl get organizationonboarding "$onboarding" -o jsonpath='{.status.organizationRef.name}')" "$org"
  check "status.billingAccountRef" "$(kubectl get organizationonboarding "$onboarding" -o jsonpath='{.status.billingAccountRef.name}')" "$billing"

  provenance organization "$org"
  check "organization display name" "$(kubectl get organization "$org" -o jsonpath='{.metadata.annotations.kubernetes\.io/display-name}')" "Nucleus"
  check "organization contact" \
    "$(kubectl get organization "$org" -o jsonpath='{.spec.contactInfo.name}/{.spec.contactInfo.email}/{.spec.contactInfo.businessName}/{.spec.contactInfo.address.country}/{.spec.contactInfo.address.city}')" \
    "Peter Gregory/peter@nucleus.example/Nucleus Inc./US/Palo Alto"
  check "Company link" "$(kubectl get company nucleus -o jsonpath="{.spec.organizationRefs[?(@.name==\"$org\")].name}")" "$org"

  provenance billingaccount "$billing" -n "$namespace"
  check "billing account currency" "$(kubectl get billingaccount "$billing" -n "$namespace" -o jsonpath='{.spec.currencyCode}')" "USD"
  check "billing account contact" \
    "$(kubectl get billingaccount "$billing" -n "$namespace" -o jsonpath='{.spec.contactInfo.name}/{.spec.contactInfo.email}/{.spec.contactInfo.businessName}/{.spec.contactInfo.address.country}/{.spec.contactInfo.address.line1}')" \
    "Nucleus Accounts/billing@nucleus.example/Nucleus Inc./US/1 Hacker Way"
  check "billing account tax IDs" "$(kubectl get billingaccount "$billing" -n "$namespace" -o jsonpath='{range .spec.taxIds[*]}{.type}={.value};{end}')" "us_ein=12-3456789;"

  check "organizations" "$(count organizations)" "1"
  check "billing accounts" "$(count billingaccounts)" "1"
  if [ "$arrangement" = arrangement ]; then
    provenance billingarrangement "$billing" -n "$namespace"
    check "arrangement" \
      "$(kubectl get billingarrangement "$billing" -n "$namespace" -o jsonpath='{.spec.type}/{.spec.billingAccountRef.name}/{.spec.applicationRef}')" \
      "Invoice/$billing/"
    check "arrangement invoice terms" \
      "$(kubectl get billingarrangement "$billing" -n "$namespace" -o jsonpath='{.spec.invoice.agreementReference}/{.spec.invoice.purchaseOrderNumber}/{.spec.invoice.accountsPayableEmail}/{.spec.invoice.creditLimit}')" \
      "MSA-NUCLEUS-1/PO-NUCLEUS-1/ap@nucleus.example/"
    case "$(kubectl get billingarrangement "$billing" -n "$namespace" -o jsonpath='{.spec.reason}')" in
    "Invoice billing granted by CRM onboarding $onboarding ($uid) for Company nucleus, authorized by User e2e-provisioning-staff at "*) ;;
    *) echo "$onboarding: arrangement reason doesn't name the onboarding and authorizing User" >&2; failed=1 ;;
    esac
    check "arrangements" "$(count billingarrangements)" "1"
  else
    check "arrangements" "$(count billingarrangements)" "0"
  fi
  ;;
billing)
  kubectl patch billingaccount "$billing" -n "$namespace" --subresource=status --type=merge -p "$3"
  ;;
arrangement-in-effect)
  kubectl patch billingaccount "$billing" -n "$namespace" --subresource=status --type=merge \
    -p "{\"status\":{\"paymentArrangement\":{\"name\":\"$billing\",\"type\":\"Invoice\"},\"conditions\":[{\"type\":\"PaymentReady\",\"status\":\"True\",\"reason\":\"InvoiceTerms\",\"message\":\"Invoice terms are active.\",\"lastTransitionTime\":\"2026-01-01T00:00:00Z\"}]}}"
  ;;
cleanup)
  kubectl delete billingarrangements,billingaccounts -n "$namespace" -l "crm.miloapis.com/organization-onboarding-uid=$uid" --ignore-not-found
  kubectl delete organization "$org" --ignore-not-found
  kubectl delete namespace "$namespace" --ignore-not-found --wait=false
  ;;
*)
  echo "unknown command $command" >&2
  exit 2
  ;;
esac

exit "$failed"

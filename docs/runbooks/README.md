# CRM runbooks

What to check when a CRM alert fires. The alerts are in
`config/components/prometheus/vmrule.yaml` and route to the platform team.

## CRMManagerDown

No `crm-manager` replica is available, so onboardings stop and staff writes to
CRM records are refused: the admission webhooks fail closed.

1. Check the pods in `crm-system` and their recent events: a crash loop, an
   image that won't pull, or a volume that won't mount (the Milo client
   certificate and the webhook certificate come from cert-manager CSI).
2. Read the manager's logs. At startup it loads `/config/config.yaml`, which is
   decoded strictly, so an unknown or misspelled key stops it, then connects
   to Milo with the mounted kubeconfig.
3. Check the `crm-manager` Flux Kustomization in `crm-system` for a failed
   apply.

## CRMReconcileErrorsHigh

A controller keeps failing to reconcile, so the records it handles aren't
progressing.

1. The alert names the controller: `organizationonboarding`, `person`,
   `platformaccess`, `provisioning`, or `redemption`.
2. Find the records that are stuck: their status conditions name the failing
   step and say why.
3. Read the manager's logs for the same records. A `forbidden` error means the
   manager lacks a permission in Milo; its permissions ship in
   `config/components/milo_rbac`.

## CRMReconcileFailing

A controller has kept failing at least one reconcile for 30 minutes. Unlike
`CRMReconcileErrorsHigh`, it fires for a single stuck record, such as one
onboarding whose organization write keeps being refused.

1. Find the failing record in the manager's logs:
   `kubectl logs -n <namespace> deployment/crm-manager | grep 'Reconciler error' | grep <controller>`
2. Read that record's status conditions; they name the failing step and say
   why. For onboardings, `ApplyFailed` means CRM's write was refused and it
   keeps retrying.
3. Then follow step 3 of `CRMReconcileErrorsHigh` above.

## CRMWebhookErrors

A webhook is returning server errors, so Milo refuses staff writes to that
kind of record.

1. The alert names the webhook. Read the manager's logs for its errors.
2. Webhooks read other records from Milo while validating, so a Milo outage or
   a missing permission shows up here too.

## CRMOnboardingNameConflict

An onboarding can't finish because a resource it would create already exists
without its mark. CRM names the onboarding's Organization, BillingAccount, and
BillingArrangement after the onboarding's UID, and treats one as its own only
when its `crm.miloapis.com/organization-onboarding-uid` label holds that UID.
It leaves any other untouched and checks again every 5 minutes. The customer
sees "Finishing setup" until it's resolved.

1. Read the condition the alert names, which says which resource is in the
   way:
   `kubectl get organizationonboarding <name> -o jsonpath='{.status.conditions[?(@.reason=="ObjectExists")].message}{"\n"}'`
2. Compare that resource's `crm.miloapis.com/organization-onboarding-uid`
   label with the onboarding's UID
   (`kubectl get organizationonboarding <name> -o jsonpath='{.metadata.uid}'`).
   Since the name comes from that UID, the resource was almost always created
   by this onboarding and later lost or changed the label, or someone created
   it by hand.
3. If its `crm.miloapis.com/onboarding` annotation names this onboarding, set
   the label back to the onboarding's UID. If it isn't this onboarding's and
   nobody uses it, delete it. CRM continues on its next check.

## CRMOnboardingWaitingOnBilling

An onboarding has waited an hour for Billing. CRM created the billing account,
and the Invoice arrangement if there is one, and is waiting for Billing to
finish. CRM watches both, so it continues by itself once Billing does. The
customer sees "Finishing setup" until then.

The alert names the condition and reason:

| Condition | Reason | Billing hasn't |
|---|---|---|
| `BillingAccountReady` | `Provisioning` | moved the BillingAccount to `Ready` |
| `BillingArrangementReady` | `ArrangementNotActive` | put the Invoice BillingArrangement in effect on the account |
| `PaymentReady` | `WaitingForBilling` | reported the account's `PaymentReady` condition at all |

1. Find the billing account. Its namespace is `organization-<organization>`:
   `kubectl get organizationonboarding <name> -o jsonpath='{.status.organizationRef.name}{" "}{.status.billingAccountRef.name}{"\n"}'`
2. Read what Billing says about it:
   `kubectl get billingaccount <account> -n organization-<organization> -o yaml`
   For `ArrangementNotActive`, also read the BillingArrangement of the same
   name in that namespace.
3. If Billing reports an error, or nothing at all, hand it to the billing
   team with the account's name. Nothing needs changing on the onboarding.

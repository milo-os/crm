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

# Email templates

The emails CRM sends, as Milo `EmailTemplate`s. Milo's notification service
renders and delivers the `Email`s CRM creates with them.

| Template | Sent when | Moves to datum-cloud/email-templates |
|---|---|---|
| `onboarding-invitation.yaml` | Staff send an onboarding invitation | Released in [datum-cloud/email-templates#153](https://github.com/datum-cloud/email-templates/pull/153) as `emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate`, the operator's default; this copy, under the same name, is for development |
| `onboarding-completed.yaml` | An onboarding completes; sent to the Opportunity owner | Request it with [`onboarding-completed-request.md`](onboarding-completed-request.md) |

Both should move to
[datum-cloud/email-templates](https://github.com/datum-cloud/email-templates),
where every Datum email shares its layout and brand. Once a template is
released there and pinned in `datum-cloud/infra`, point the operator config
at its name (`invitationEmailTemplate`, `completionEmailTemplate` in
`internal/config/config.go`) and delete the file here.

To request the completion email, open a
[New Email Template Request](https://github.com/datum-cloud/email-templates/issues/new?template=new-template-request.yml)
and fill it in from `onboarding-completed-request.md`, which follows the form
section by section.

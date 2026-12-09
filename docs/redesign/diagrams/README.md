# Redesign diagrams

- `architecture.svg`: the deployed system. Claude (MCP) and the browser
  (React workspace plus Go-template pages) reach one API Gateway HTTP API,
  which routes to moose-approver, moose-email and moose-calendar. It also shows
  the attachment sweeper, DynamoDB, KMS and Secrets Manager, S3, Google APIs,
  and Microsoft Graph (flag off). The calendar's approver calls and the EventBridge
  schedules are left out to stay under the edge cap.
- `approval-sequence.svg`: one approved email send, from `email_request_send` to
  `email_send_status`. The dispatch runs inside the `email_send_status` call.

Drawn from `deploy/terraform/email/*.tf`, `internal/email/sendflow`,
`internal/approver/api`, `internal/approver/pages`, `cmd/moose-*` and the
redesign plan, at commit e2b64ba. Both are hand-placed SVGs linted with the
cf:diagram linter against `internal/webui/tokens.css`.

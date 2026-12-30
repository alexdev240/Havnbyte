# Interface and identity

**Havnbyte** · A self-hosted S3 gateway for Google Drive.

Use the [original transparent mark](design/havnbyte.png) with the wordmark in the expanded sidebar and the symbol alone for narrow navigation. Keep the angled, connected H recognizable at favicon scale. Supply optimized small assets. English only.

## Reference views

![Desktop dark dashboard](design/overview-dark.png)

![Mobile light overview and file browser](design/mobile-light.png)

These images define visual direction and density. All names, rates, graph values and timestamps are illustrative. Build the interface from accessible components and live data. Never load a mockup as the interface or seed example backups in production.

## Visual language

React, strict TypeScript, Tailwind CSS and shadcn/ui. Quiet neutral palette with indigo reserved for interaction, selected navigation and transfers. Follow the system theme on first use and allow system, dark and light selection. Use local fonts and assets. Aim for a precise Linear-style desktop experience with fast, deliberate motion.

| Token | Light | Dark |
| --- | --- | --- |
| Canvas | #FAFAFA | #0A0A0B |
| Surface | #FFFFFF | #131315 |
| Border | #E5E5E5 | #27272A |
| Text | #171717 | #FAFAFA |
| Accent | #4F46E5 | #818CF8 |
| Success | #15803D | #4ADE80 |

Use a compact readable sans such as Inter, tabular figures and monospace for keys, hashes and paths. Start at 14 px body, 12–13 px metadata, 28–32 px page title, 4 px spacing grid, 12 px panel radius, 1 px borders and 24–32 px desktop page gutters. Aim for strong contrast, clear focus indicators, subtle hover feedback and short transitions with reduced-motion support. Avoid decorative clutter.

## Flow and information hierarchy

- **Login** · Centered local login and configured Pocket ID action over a subtle animated background. Calm errors and obvious recovery. Keep identity-provider failures distinct from a disabled account.
- **Setup** · One-time claim → local administrator → trusted LAN address → personal Google OAuth → folder and cache check → first bucket → named key → endpoint and validation. Save progress safely. Show exact endpoint, bucket, region, addressing mode and one-time secret with separate copy controls. Guide users through AMP and Coolify in docs.
- **Overview** · Show connection state, account and cache pressure, verified backups, historical traffic, active progress and rates, queue, failures, recent backups and health. Put degraded state and the oldest unverified copy above decorative statistics. Distinguish stale information from zero. Give charts accessible summaries.
- **Buckets** · Destination, acknowledgement policy and its risk, quota, retention preview, inactivity threshold and cache policy. Destructive actions show affected count and destination before confirmation.
- **Files** · Breadcrumbs, keyboard search, sorting, pagination, multi-selection, bulk actions, downloads, details, object ID, size, hash, status and version time. Offer recovery for accessible missing items. Preview multiple affected paths before bulk trash. Make no promise that an item is recoverable without checking.
- **Transfers** · Queued, receiving, uploading, verifying, retry scheduled, failed, locally accepted and verified states. Show bytes, rate, useful ETA, last error, next retry and safe retry controls. Explain whether an action affects incoming data.
- **Access Keys** · Name, grants matrix, last use, secret shown once, rotation overlap and revoke flow.
- **Activity** · Filterable redacted audit trail, incident details and links to corrective actions.
- **Settings** · Connection, storage, network, authentication, schedules, limits, notification tests, reports, history, updates, export, recovery and system diagnostics.

Use a collapsible left sidebar on desktop. On mobile use a drawer for every page and compact shortcuts to common destinations. Stack metrics, switch wide rows to touch-friendly lists and detail sheets. Make actions reachable at 360 px without horizontal page scroll. Provide keyboard navigation, accessible labels, non-color status cues, meaningful empty states, loading skeletons, reconnect behavior and concise error recovery. Never hide a failed transfer behind a green service indicator.

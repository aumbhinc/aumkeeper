# Maintenance Portal

Tracking issue #1828. Open **Aum To-Do → Maintenance Portal** or visit
`/tasks?view=maintenance` in a signed-in workspace.

1. Choose **Report issue**. Enter the problem, then add the work address,
   symptoms and error messages in the details field. Attach photos if useful.
2. Choose an assignee, priority and due date. Manager review is selected by
   default. Choose **Create maintenance order**.
3. Open **View order MO-…**. Review the business name, assignment, details
   and photos. Leave confidential information out of the shared fields.
4. **Print / Save PDF** uses the browser print dialog. Check the photo preview
   before sending. **Share text** appears on supported devices and excludes
   photos. The order URL itself requires workspace access.
5. Track the repair in the portal or in Aum To-Do. Both show the same task.
   The completed and cancelled filters retain the order history.

## Implementation

Orders use the existing task ID and the maintenance task kind. The migration
classifies work tasks linked to routine rounds within the same workspace.
Reverting the migration preserves task records but resets their maintenance
classification to work. New routine repairs and repeat occurrences retain
the maintenance kind. Search matches task titles and notes.

Run `go test ./cmd/myapp -run '^TestMaintenancePortal$'` with
`TEST_DATABASE_URL` pointing to a disposable PostgreSQL database.

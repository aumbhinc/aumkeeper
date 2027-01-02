# Owner tax forms

This feature starts disabled. It uses the March 2024 IRS [Form W-9](https://www.irs.gov/pub/irs-pdf/fw9.pdf) as the basis for a substitute. Before activation, review the current [requester instructions](https://www.irs.gov/pub/irs-pdf/iw9.pdf), electronic signature and retention requirements, authorized signer identification and recipient acceptance with the responsible tax and security reviewers. No IRS approval is implied.

## Configuration

Apply the normal migration. Supply TAX_FORMS_KEY from the deployment secret manager as standard base64 encoding of 32 independent random bytes. All replicas in one environment need the same key. Use distinct keys for different environments. Keep a recoverable backup separate from the database. Losing the key loses access to the encrypted documents. Replacing the key requires a controlled re-encryption migration and restore rehearsal. Never put it in source control or logs.

Without a valid key the links are hidden and the owner endpoint returns 503. To disable access, remove the runtime secret while preserving its backup. Roll back the binary if necessary. The down migration destroys document history and must stay off databases containing real records.

## Owner workflow

Open Business settings and select Tax & compliance. Confirm the taxpayer identity, address and withholding choice against your records. Download the full review copy privately. Confirm both acknowledgments and type the authorized signer name. A saved signature produces one PDF for that profile revision. Saving a new profile preserves earlier signed copies. The signer's name is a typed attestation under the authenticated owner account. The service does not independently verify identity or match a TIN with the IRS.

Use the official form for unsupported classifications, line 3b, special exemptions, pending TINs and characters outside printable ASCII. Use secure delivery directly to the requester. Do not upload sensitive forms to issues or chat.

From Suppliers, select Tax documents. Draft an email when a supplier has a suitable email address or copy the wording. Record the request after sending. A new request supersedes the received status while retaining the previous download. Only upload trusted documents. File checks are limited to size and PDF markers. A received status means the owner saved a file. Review it manually. Check the prior year's statement separately for payment eligibility, excluded payment methods and corrections. AumKeeper does not file returns.

## Release checks

Use synthetic data in a disposable environment. Test a second workspace and admin, replay a signature, change the profile before signing in an old tab, inspect both withholding options and confirm the downloaded PDF. Check restricted access and absence of form contents in telemetry and model requests. Review document retention, malware scanning and key recovery before enabling customer uploads. The AI explanations use fixed questions and existing Aum entitlements and limits.

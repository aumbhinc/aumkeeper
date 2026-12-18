# Email deliverability (#40)

Confirm actual MAIL_FROM domain and SMTP provider without exposing credentials. Publish the provider-authorized SPF record (one SPF policy per domain), DKIM selector records and DMARC policy. Do not guess provider records or overwrite existing authorized senders. Start DMARC monitoring if needed and review reports before enforcement.

For aumkeeper.com, if confirmed as the From domain, inspect `dig +short TXT aumkeeper.com` and `dig +short TXT _dmarc.aumkeeper.com`; inspect DKIM using the provider's actual selector. DNS existence alone does not prove alignment.

Request sign-in links using controlled Gmail and Outlook accounts. Verify inbox placement, AumKeeper display name, SPF/DKIM/DMARC results in received headers, aligned From domain and successful sign-in. Record timestamps and pass/fail results without sharing login URLs, tokens or full personal headers. Repeat after DNS changes propagate. Close #40 only when both inbox tests and DNS checks pass.

## Recorded results

Public DNS checked on 14 Dec 2026 (#40, comment of 15 Dec 2026 03:30Z). Not re-checked since.

- SPF and DKIM: published for the sending subdomain `send.aumkeeper.com` (SPF) and the `resend._domainkey` selector (DKIM). Sending works.
- DMARC: `p=none` with no report address (`rua`), so there are no reports and no protection yet.
- Root domain: `aumkeeper.com` has no MX record, so mail to the published support address bounces. The owner steps to route it are in #40.
- Inbox placement: the Gmail and Outlook tests above have not been run.

#40 stays open until the support address receives mail, DMARC sends reports and both inbox tests pass.

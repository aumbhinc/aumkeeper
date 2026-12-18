# AumKeeper 100 — commercial playbook (#150)

Mission: protect business assets, automate business operations, maximize profitability. These are objectives, not guaranteed financial outcomes.

## Target and offers

$6,900 in **verified normalized monthly recurring revenue (MRR)** is the commercial target (#139/#232). Plans and prices are in the [plan table](production-configuration.md#approved-saas-catalog): Intelligent is monthly and Specialist is weekly per location, normalized at 52/12 weeks per month. Count only active, paid subscriptions, excluding trials, unpaid and canceled accounts. Report collected cash separately from MRR. For illustration only, 2 Specialist locations plus 14 Intelligent workspaces = $6,946 normalized MRR (2 × $2,990 + 14 × $69), before churn or discounts.

Intelligent: self-service operating software with Aum; demonstrate only verified available workflows. Specialist: separately scoped implementation and operational assistance; agree deliverables, capacity, exclusions and service terms before selling. One Specialist location contributes about $2,990.00 normalized monthly recurring revenue ($690 × 52 weeks / 12 months). Pricing displayed to customers must say **per week per location**, never per month. Production purchase is gated on #234, #141 and #38. Do not promise unlimited consulting or unverified integrations. Validate both offers through interviews and actual paid commitments.

Milestones on the way (Founder Executive Order 021, 18 Dec 2026): the first paying customer ($69 MRR), the first five ($345), the first 25 ($1,725) and the first 100 ($6,900). The first purchases are in-person orders with no card: see [commercial-activation.md](commercial-activation.md).

Initial segment: owner-operated independent convenience and specialty retail businesses with recurring inventory, sales and staff workflows. Expand after pilot evidence. Picayune G Mart is a potential pilot, not a platform dependency.

## Repeatable acquisition

1. Identify qualified businesses through local visits, referrals and permission-based outreach.
2. Ask how owners currently reconcile sales, count inventory and delegate work; quantify the cost of their current workflow.
3. Demonstrate one relevant workflow in a synthetic demo workspace: product, sale, stock change, invoice and owner dashboard; optionally staff assignment and review. Verify each step before the demo. Never expose another tenant's data.
4. Invite to the free trial (one month: 30 days, `domain.TrialLength` in `internal/domain/subscription.go`) only after production sign-in and billing readiness are verified. While early access is on (`domain.EarlyAccess`, `internal/domain/early_access.go`), there is no trial clock and nothing can be ordered. Guide the first meaningful workflow within 48 hours.
5. Check in on days 2 and 7 and in the week before the trial ends, with consent. Resolve blockers, discuss measured value, offer paid Intelligent. Respect opt-outs.
6. Review retention and verified paid status weekly. Request referrals and separate testimonial consent after demonstrated value.

## Planning model (assumptions, not observed conversion)

500 qualified conversations x 40% trial start x 50% trial-to-paid = 100 gross Intelligent paid acquisitions before churn (an illustrative all-Intelligent route to the same MRR target). At 25 qualified conversations/week this is 20 weeks, excluding ramp and conversion lag. Replace assumptions with measured cohort rates. Track net active paid businesses, not cumulative signups.

Weekly metrics: qualified conversations, demos, trials, activated workspaces, verified paid Intelligent workspaces and Specialist locations, cancellations, net paid growth, normalized MRR, support time, acquisition spend and conversion by cohort. Existing admin activation dashboard supports some of these; record outreach and cost metrics separately until integrated.

## Unit economics

Intelligent contribution = $69 minus actual payment fees, allocated hosting/storage/email and variable support cost. Illustrative variable cost $14/month gives $55 contribution (79.7% margin before fixed costs); illustrative CAC $110 gives two-month contribution payback. Neither cost is verified. Include founder sales time at a reasonable hourly rate in CAC. Specialist contribution = the weekly price per location minus direct delivery labor, travel, infrastructure and payment costs attributable to that week. Account for collection frequency and delivery capacity. Validate capacity and scope before quoting.

## Demo and onboarding script

Ask: "What takes the most time to keep your business under control?" Show one end-to-end workflow and its resulting record. Ask what would make that workflow valuable enough to pay for Intelligent. Set the next action together. Never guarantee profit improvement or claim live checkout, accounting accuracy, payment processing or automation beyond verified capabilities.

## After onboarding

Use the [customer first-value playbook](customer-first-value.md) for assisted setup, weekly check-ins, and evidence of customer outcomes.

## Release gate

Owner approves offer scope, pricing and claims; verify billing, security, recovery, support and onboarding before paid launch. Attach pilot outcomes (#149), actual cost model, demo rehearsal and paid conversion evidence. Close #150 only after acceptance criteria and relevant CI pass. No unsolicited bulk messaging or fabricated testimonials.

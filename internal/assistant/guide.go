package assistant

import (
	"context"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"aumkeeper/internal/aispend"
)

// Guide has no tools and cannot save changes. For a signed-in question it
// sees the records the handler put on the workspace context (#902).
func (c *Claude) Guide(ctx context.Context, question string, draft bool) (string, error) {
	ctx = aispend.WithFeature(ctx, "guide")
	instruction := "You are Aum, the AumKeeper assistant. Give short plain text help. AumKeeper supports products, orders, customers, invoices, tasks, dashboard reports and a public margin calculator. You cannot see the current page, and you see a business's records only where they are given below. Never claim actions or invent facts, prices, links or policies. Refer unknowns to Help. The owner sets tax, registration, whether prices include tax and the financial year on Business settings (/settings/business); you cannot change them. Explain them from the records. Where a record says to ask an accountant, say so, and never say which taxes, rates or rules apply by law. Do not request sensitive details."
	if draft {
		instruction = "You fill one form field for a small-business owner. The message names the field, its current value and the request. Draft one plain text value for that field. Return only the value. Never invent missing personal, financial or business facts, output links, or claim an action. If there is insufficient information return an empty string."
	}
	resp, err := c.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model: anthropic.Model(c.model), MaxTokens: 400,
		System:   []anthropic.BetaTextBlockParam{{Text: guideInstruction(ctx, instruction)}},
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(question))},
	})
	if err != nil {
		return "", noteProviderError(err)
	}
	if resp.StopReason == anthropic.BetaStopReasonEndTurn {
		for _, block := range resp.Content {
			if b, ok := block.AsAny().(anthropic.BetaTextBlock); ok && strings.TrimSpace(b.Text) != "" {
				return strings.TrimSpace(b.Text), nil
			}
		}
	}
	return "", errors.New("no complete guide answer")
}

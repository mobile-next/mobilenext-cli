package api

import (
	"context"
	"net/url"
	"time"
)

// Balance is the organization's plan and what is left of it.
type Balance struct {
	Object         string            `json:"object"`
	AccountType    string            `json:"accountType"`
	OverageCapUSD  float64           `json:"overageCapUsd"`
	Subscription   *Subscription     `json:"subscription"`
	Resources      []ResourceBalance `json:"resources"`
	CanAddCard     bool              `json:"canAddCard"`
	GrantAvailable bool              `json:"grantAvailable"`
	// Pro is set on the pay-as-you-go plan only.
	Pro *ProBalance `json:"pro,omitempty"`
}

// Subscription backs a paid plan.
type Subscription struct {
	Status            string    `json:"status"`
	CurrentPeriodEnd  time.Time `json:"currentPeriodEnd"`
	CancelAtPeriodEnd bool      `json:"cancelAtPeriodEnd"`
}

// ResourceBalance is what is left of one metered resource.
type ResourceBalance struct {
	Resource string `json:"resource"`
	// SecondsRemaining is negative once a paid plan is into overage.
	SecondsRemaining int64      `json:"secondsRemaining"`
	PeriodStart      *time.Time `json:"periodStart"`
	PeriodEnd        *time.Time `json:"periodEnd"`
	NextDailyGrantAt *time.Time `json:"nextDailyGrantAt"`
}

// ProBalance is the state of the pay-as-you-go plan.
type ProBalance struct {
	BillingState         string        `json:"billingState"`
	RecoveryURL          *string       `json:"recoveryUrl"`
	SecondsRemaining     int64         `json:"secondsRemaining"`
	OwedUSD              float64       `json:"owedUsd"`
	ChargeLimitUSD       float64       `json:"chargeLimitUsd"`
	ChargeLimitIsDefault bool          `json:"chargeLimitIsDefault"`
	TierLimitUSD         float64       `json:"tierLimitUsd"`
	PricePerMinuteUSD    float64       `json:"pricePerMinuteUsd"`
	MonthUsage           ProMonthUsage `json:"monthUsage"`
	UsageLimitUSD        float64       `json:"usageLimitUsd"`
	UsageLimitIsDefault  bool          `json:"usageLimitIsDefault"`
}

// ProMonthUsage covers this calendar month, UTC.
type ProMonthUsage struct {
	Seconds     int64   `json:"seconds"`
	BillableUSD float64 `json:"billableUsd"`
	ChargedUSD  float64 `json:"chargedUsd"`
}

// UsageTransaction is one change to a balance.
type UsageTransaction struct {
	Object        string `json:"object"`
	TransactionID string `json:"transactionId"`
	AccountID     string `json:"accountId,omitempty"`
	Resource      string `json:"resource"`
	Type          string `json:"type"`
	// Seconds is positive for a grant and negative for usage.
	Seconds      int64     `json:"seconds"`
	BalanceAfter int64     `json:"balanceAfter"`
	Description  string    `json:"description,omitempty"`
	AllocationID string    `json:"allocationId,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

// GetBalance returns the organization's plan and balance.
func (c *Client) GetBalance(ctx context.Context) (*Balance, error) {
	balance := &Balance{}
	if err := c.get(ctx, "/api/v1/billing/balance", nil, balance); err != nil {
		return nil, err
	}
	return balance, nil
}

// ListUsage returns a page of the organization's usage ledger, newest first.
func (c *Client) ListUsage(ctx context.Context, page PageRequest) (*Page[UsageTransaction], error) {
	query := url.Values{}
	page.apply(query)
	return getPage[UsageTransaction](ctx, c, "/api/v1/billing/usage", query)
}

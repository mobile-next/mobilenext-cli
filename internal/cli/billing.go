package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

// enterprisePlan is not metered, so its balance means nothing.
const enterprisePlan = "enterprise"

func newBillingCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "billing", Short: "See your plan, remaining minutes and usage"}
	addCommands(cmd, newBillingBalanceCmd(env), newBillingUsageCmd(env))
	return cmd
}

func newBillingBalanceCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "balance",
		Short: "Show your plan and what is left of it",
		Long: `Show your plan and what is left of it. Usage is counted in device time. A negative balance is
time past what the plan includes.

JSON: {"accountType","overageCapUsd","subscription","resources":[{"resource","secondsRemaining",...}],"pro",...}`,
		Example: `  mobilenext billing balance --jq '.resources[] | select(.resource == "mobile") | .secondsRemaining'`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			balance, err := client.GetBalance(cmd.Context())
			if err != nil {
				return err
			}
			return env.print(balance, balanceRows(balance))
		},
	}
}

func balanceRows(balance *api.Balance) [][]string {
	rows := [][]string{{"Plan", balance.AccountType}}
	if balance.AccountType == enterprisePlan {
		return append(rows, []string{"Remaining", "unlimited"})
	}
	for i := range balance.Resources {
		resource := &balance.Resources[i]
		rows = append(rows, []string{"Remaining, " + resource.Resource, formatSeconds(resource.SecondsRemaining)})
		if resource.PeriodEnd != nil {
			rows = append(rows, []string{"Period ends", formatTime(*resource.PeriodEnd)})
		}
		if resource.NextDailyGrantAt != nil {
			rows = append(rows, []string{"Next free minutes", formatTime(*resource.NextDailyGrantAt)})
		}
	}
	if balance.OverageCapUSD > 0 {
		rows = append(rows, []string{"Overage cap", formatUSD(balance.OverageCapUSD)})
	}
	if balance.Subscription != nil {
		rows = append(rows, []string{"Subscription", strings.ReplaceAll(balance.Subscription.Status, "_", " ")})
	}
	if pro := balance.Pro; pro != nil {
		rows = append(rows,
			[]string{"Billing", strings.ReplaceAll(pro.BillingState, "_", " ")},
			[]string{"Owed now", formatUSD(pro.OwedUSD)},
			[]string{"This month", formatUSD(pro.MonthUsage.BillableUSD) + " of " + formatUSD(pro.UsageLimitUSD)},
		)
		if pro.RecoveryURL != nil {
			rows = append(rows, []string{"Fix it at", *pro.RecoveryURL})
		}
	}
	return rows
}

func formatUSD(amount float64) string {
	return fmt.Sprintf("$%.2f", amount)
}

func newBillingUsageCmd(env *runtimeEnv) *cobra.Command {
	paging := &listFlags{}
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "List what changed your balance",
		Long: `List what changed your balance, newest first: plan and daily grants, device time, coupons.

JSON: {"object":"list","data":[{"type","seconds","balanceAfter","allocationId","createdAt",...}],"nextCursor"}`,
		Example: `  mobilenext billing usage --limit 10
  mobilenext billing usage --all --jq '[.data[] | select(.type == "device-usage") | .seconds] | add'`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			header := []string{"DATE", "TYPE", "CHANGE", "BALANCE", "DESCRIPTION"}
			return runList(cmd.Context(), env, paging, client.ListUsage, header, func(entry *api.UsageTransaction) []string {
				return []string{
					formatTime(entry.CreatedAt), entry.Type, formatSeconds(entry.Seconds),
					formatSeconds(entry.BalanceAfter), orDash(entry.Description),
				}
			})
		},
	}
	paging.register(cmd)
	return cmd
}

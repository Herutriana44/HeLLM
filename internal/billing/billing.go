package billing

type BillingEngine interface {
	Charge(userID string, tokens int) error
	CheckQuota(userID string) (bool, error)
}

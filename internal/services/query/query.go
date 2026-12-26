// Package query has what the screens and the other services read.
package query

import (
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/account"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/connection"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/installment"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/postgres/sale"
)

// UseCase is a struct that aggregates the repositories for simplified access in the use cases.
type UseCase struct {
	AccountRepo     account.Repository
	ConnectionRepo  connection.Repository
	SaleRepo        sale.Repository
	InstallmentRepo installment.Repository
}

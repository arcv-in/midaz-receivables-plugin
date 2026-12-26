package in

import (
	"testing"
	"time"

	"github.com/LerianStudio/midaz-plugin-receivables/internal/domain"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
)

// TestSales_OfTheCompany tests that each list is limited to the company, and the database failing.
func TestSales_OfTheCompany(t *testing.T) {
	ofCompany := gomock.Cond(func(f domain.SalesReportFilter) bool { return f.CompanyID == companyA })

	for path, expect := range map[string]func(s *server, err error){
		"/v1/agenda": func(s *server, err error) {
			s.installments.EXPECT().FindAgenda(whatever, companyA, "").Return([]domain.AgendaEntry{}, err)
		},
		"/v1/sales": func(s *server, err error) {
			s.sales.EXPECT().FindAll(whatever, domain.SaleListFilter{CompanyID: companyA}).Return([]domain.SaleView{}, &domain.SalesTotals{}, err)
		},
		"/v1/reports/sales": func(s *server, err error) {
			s.sales.EXPECT().SumByKind(whatever, ofCompany).Return([]domain.SalesSlice{}, err)
		},
		"/v1/reports/losses": func(s *server, err error) {
			s.sales.EXPECT().SumLosses(whatever, ofCompany).Return([]domain.LossSlice{}, err)
		},
	} {
		s := ready(t)
		expect(s, nil)

		status, body := s.person("GET", path, "")
		assert.Equal(t, 200, status, path)
		assert.Contains(t, body, `"items":[]`, path)

		expect(s, errDown)

		status, _ = s.person("GET", path, "")
		assert.Equal(t, 500, status, path)
	}
}

// TestGetSales tests the filters.
func TestGetSales(t *testing.T) {
	day := func(d int) *time.Time {
		at := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
		return &at
	}

	s := ready(t)
	s.sales.EXPECT().FindAll(whatever, domain.SaleListFilter{
		CompanyID: companyA, ConnectionID: connectionA, NSU: "98", Statuses: []domain.SaleStatus{domain.SaleStatusCancelled, domain.SaleStatusChargeback},
		From: day(1), To: day(31), ReversedFrom: day(2), ReversedTo: day(3), Limit: 20, Offset: 40,
	}).Return([]domain.SaleView{{ID: saleA}}, &domain.SalesTotals{Count: 7}, nil)

	status, body := s.person("GET", "/v1/sales?connectionId="+connectionA+
		"&status=cancelled,CHARGEBACK&nsu=98&from=2026-12-01&to=2026-12-31&reversedFrom=2026-12-02&reversedTo=2026-12-03&limit=20&offset=40", "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"count":1`)
	assert.Contains(t, body, `"total":7`)

	for _, q := range []string{"connectionId=x", "status=PAID", "from=01/12/2026", "to=x", "reversedFrom=x", "limit=-1", "offset=abc"} {
		refuses(t, 400, "GET", map[string]string{"/v1/sales?" + q: ""})
	}
}

// TestReportFilters tests what the agenda and the reports refuse.
func TestReportFilters(t *testing.T) {
	refuses(t, 400, "GET", map[string]string{
		"/v1/agenda?connectionId=x": "", "/v1/reports/sales?connectionId=x": "", "/v1/reports/sales?from=x": "", "/v1/reports/losses?to=x": "",
	})
}

// TestGetSale tests a sale of the company, one of another and an address that is not an id.
func TestGetSale(t *testing.T) {
	s := ready(t)
	s.sales.EXPECT().Find(whatever, companyA, saleA).Return(&domain.SaleView{ID: saleA, ConnectionID: connectionA, NSU: "NSU1"}, nil)
	s.installments.EXPECT().FindBySale(whatever, connectionA, "NSU1").Return([]domain.Installment{hundred(1)}, nil)
	s.sales.EXPECT().Find(whatever, companyB, saleA).Return(nil, domain.ErrSaleNotFound)

	status, body := s.person("GET", "/v1/sales/"+saleA, "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"installmentNumber":1`)

	status, _ = s.send("GET", "/v1/sales/"+saleA, "", bearer(gatewayToken, companyB))
	assert.Equal(t, 404, status)

	refuses(t, 404, "GET", map[string]string{"/v1/sales/not-a-uuid": ""})
}

// TestGetChanges tests the position from which another service goes on reading.
func TestGetChanges(t *testing.T) {
	const path = "/v1/internal/sales/changes"

	s := ready(t)
	s.sales.EXPECT().FindChanges(whatever, domain.SaleChangeCursor{Since: time.Date(2026, 12, 23, 10, 0, 0, 123456000, time.UTC), AfterID: saleA}, 5).
		Return([]domain.SaleChange{{SaleView: domain.SaleView{ID: saleA}, CompanyID: companyA}}, nil)

	status, body := s.service("GET", path+"?since=2026-12-23T10:00:00.123456Z&afterId="+saleA+"&limit=5", "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"companyId":"`+companyA+`"`)

	for _, q := range []string{"since=yesterday", "afterId=1"} {
		status, _ := s.service("GET", path+"?"+q, "")
		assert.Equal(t, 400, status, q)
	}

	s.sales.EXPECT().FindChanges(whatever, domain.SaleChangeCursor{}, 0).Return(nil, errDown)

	status, _ = s.service("GET", path, "")
	assert.Equal(t, 500, status)
}

// TestReverseSale tests what the person says about the reversal, and that a failure halfway tells what was already undone.
func TestReverseSale(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/sales/NSU1/chargeback"
	first, second := hundred(1), hundred(2)
	first.Status, second.Status = domain.InstallmentStatusReconciled, domain.InstallmentStatusReconciled
	second.ID = "inst_2"

	s := ready(t)
	s.installments.EXPECT().FindBySale(whatever, connectionA, "NSU1").Return([]domain.Installment{first, second}, nil).Times(2)
	s.installments.EXPECT().MarkReversed(whatever, "inst_2", gomock.Cond(func(r domain.InstallmentReversal) bool {
		return r.Status == domain.InstallmentStatusChargeback && r.Reason == "fraude" && r.LostFee.IsZero()
	}))

	status, body := s.person("POST", path, `{"reason":"fraude","installmentNumbers":[2],"feeReturned":true}`)
	assert.Equal(t, 200, status)
	assert.Contains(t, body, `"kind":"CHARGEBACK"`)
	assert.Contains(t, body, `"action":"ACQUIRER_DEBT_RECORDED"`)

	s.installments.EXPECT().MarkReversed(whatever, "inst", whatever)
	s.installments.EXPECT().MarkReversed(whatever, "inst_2", whatever).Return(errDown)

	status, body = s.person("POST", path, "")
	assert.Equal(t, 500, status)
	assert.Contains(t, body, `"error":"internal error"`)
	assert.Contains(t, body, `"installmentNumber":1`)
	assert.NotContains(t, body, `"installmentNumber":2`)

	refuses(t, 400, "POST", map[string]string{path: "{"})
}

// TestSetFeeReturned tests the correction, and a body without the answer.
func TestSetFeeReturned(t *testing.T) {
	path := "/v1/connections/" + connectionA + "/sales/NSU1/fee-returned"
	undone := hundred(1)
	undone.Status = domain.InstallmentStatusCancelled

	s := ready(t)
	s.installments.EXPECT().FindBySale(whatever, connectionA, "NSU1").Return([]domain.Installment{undone}, nil)
	s.installments.EXPECT().MarkReversed(whatever, "inst", whatever)

	status, _ := s.person("PUT", path, `{"returned":false}`)
	assert.Equal(t, 204, status)

	s.installments.EXPECT().FindBySale(whatever, connectionA, "NSU1").Return([]domain.Installment{hundred(1)}, nil)

	status, _ = s.person("PUT", path, `{"returned":false}`)
	assert.Equal(t, 409, status)

	refuses(t, 400, "PUT", map[string]string{path: "{"})
}

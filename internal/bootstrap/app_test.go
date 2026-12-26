package bootstrap

import (
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	libLog "github.com/LerianStudio/lib-commons/v2/commons/log"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/adapters/http/in"
	"github.com/LerianStudio/midaz-plugin-receivables/internal/services/command"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewApp tests that the use cases are connected to the database and to the routes.
func TestNewApp(t *testing.T) {
	const id = "aaaaaaaa-0000-4000-8000-000000000002"

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery("FROM receivables_accounts").WithArgs(id).WillReturnRows(sqlmock.NewRows(nil))

	useCases := NewUseCases(db, Outside{}, nil, command.Options{})
	assert.False(t, useCases.Command.Now().IsZero())

	app := NewApp(useCases, in.Tokens{Internal: "token"}, "", &libLog.NoneLogger{}, nil)

	request := httptest.NewRequest("GET", "/v1/accounts/receivables/"+id, nil)
	request.Header.Set("Authorization", "Bearer token")

	response, err := app.Test(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, 404, response.StatusCode)
	assert.NoError(t, mock.ExpectationsWereMet())
}

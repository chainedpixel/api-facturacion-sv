package application

import (
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainedpixel/api-facturacion-sv/internal/application/dte"
	domainDTE "github.com/chainedpixel/api-facturacion-sv/internal/domain/core/dte"
	"github.com/chainedpixel/api-facturacion-sv/internal/infrastructure/adapters/transmitter/hacienda_error"
	"github.com/chainedpixel/api-facturacion-sv/pkg/mapper"
	test "github.com/chainedpixel/api-facturacion-sv/tests"
	"github.com/chainedpixel/api-facturacion-sv/tests/fixtures"
	"github.com/chainedpixel/api-facturacion-sv/tests/mocks"
)

// rejectionFixture builds a GenericDTEUseCase whose transmission fails with transmitErr, exposing the sequence manager
// and DTE manager mocks so each test states what must happen to the reserved number.
type rejectionFixture struct {
	useCase    *dte.GenericDTEUseCase
	seqManager *mocks.MockSequentialNumberManager
	dteManager *mocks.MockDTEManager
}

func newRejectionFixture(t *testing.T, transmitErr error) *rejectionFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	authManager := mocks.NewMockAuthManager(ctrl)
	dteService := mocks.NewMockDTEService(ctrl)
	dteManager := mocks.NewMockDTEManager(ctrl)
	transmitter := mocks.NewMockBaseTransmitter(ctrl)
	seqManager := mocks.NewMockSequentialNumberManager(ctrl)

	document := map[string]interface{}{
		"identificacion": map[string]interface{}{
			"tipoDte":          "01",
			"numeroControl":    testControlNumber,
			"codigoGeneracion": testGenerationCode,
		},
	}
	authManager.EXPECT().GetIssuer(gomock.Any(), uint(1)).Return(fixtures.CreateDefaultIssuer(), nil)
	dteService.EXPECT().Create(gomock.Any(), gomock.Any(), uint(1)).Return(document, nil)
	transmitter.EXPECT().RetryTransmission(gomock.Any(), gomock.Any(), "token", "NIT-1").Return(nil, transmitErr)

	requestMapper := &mapper.MapperAdapter{
		MapFunc: func(interface{}, *domainDTE.IssuerDTE, ...interface{}) (interface{}, error) { return document, nil },
	}
	useCase := dte.NewGenericDTEUseCase(authManager, dteManager, transmitter, dteService, seqManager, requestMapper,
		func(domain interface{}) interface{} { return domain }, nil, nil)

	return &rejectionFixture{useCase: useCase, seqManager: seqManager, dteManager: dteManager}
}

func haciendaRejection(code, description string, observations ...string) *hacienda_error.HaciendaResponseError {
	return &hacienda_error.HaciendaResponseError{
		Status:       hacienda_error.StatusRejected,
		Code:         code,
		Description:  description,
		Observations: observations,
	}
}

// TestHaciendaRejectionReleasesReservationForReuse guards the no-gap rule at use case level: a document rejected by
// Hacienda releases its number with the Hacienda code (so the next emission reuses it) and is never persisted, which
// keeps the number free of a stored DTE and therefore reusable.
func TestHaciendaRejectionReleasesReservationForReuse(t *testing.T) {
	test.TestMain(t)

	cases := map[string]struct {
		rejection      *hacienda_error.HaciendaResponseError
		expectedReason string
	}{
		"096 does not comply with the regulation": {
			rejection:      haciendaRejection("096", "DOCUMENTO NO CUMPLE CON NORMATIVA DE CUMPLIMIENTO", "Campo #/receptor/numDocumento no cumple el formato requerido"),
			expectedReason: "DOCUMENTO NO CUMPLE CON NORMATIVA DE CUMPLIMIENTO | Observaciones: Campo #/receptor/numDocumento no cumple el formato requerido",
		},
		"007 value not allowed": {
			rejection:      haciendaRejection("007", "[emisor.direccion.distrito] VALOR NO ES PERMITIDO"),
			expectedReason: "[emisor.direccion.distrito] VALOR NO ES PERMITIDO",
		},
		"004 already registered is released with its code so the repository skips it": {
			rejection:      haciendaRejection("004", "[identificacion.numeroControl] YA EXISTE UN REGISTRO CON ESE VALOR"),
			expectedReason: "[identificacion.numeroControl] YA EXISTE UN REGISTRO CON ESE VALOR",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRejectionFixture(t, tc.rejection)

			f.seqManager.EXPECT().ReleaseReservation(gomock.Any(), testControlNumber, tc.expectedReason, tc.rejection.Code, uint(1)).Return(nil)
			f.seqManager.EXPECT().ConfirmReservation(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			f.dteManager.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			_, _, err := f.useCase.Create(advContext(), struct{}{})

			require.Error(t, err)
			var haciendaErr *hacienda_error.HaciendaResponseError
			assert.True(t, errors.As(err, &haciendaErr), "the Hacienda rejection must reach the caller")
		})
	}
}

// TestContingencyKeepsReservation checks that a transmission failure handled as contingency keeps the reserved number,
// because the document is delivered with it and transmitted later.
func TestContingencyKeepsReservation(t *testing.T) {
	test.TestMain(t)

	f := newRejectionFixture(t, errors.New("dial tcp: i/o timeout"))

	f.seqManager.EXPECT().ReleaseReservation(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	f.seqManager.EXPECT().ConfirmReservation(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	_, _, err := f.useCase.Create(advContext(), struct{}{})
	require.Error(t, err)
}

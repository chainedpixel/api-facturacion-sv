package repositories

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/chainedpixel/api-facturacion-sv/internal/domain/dte/dte_documents"
	"github.com/chainedpixel/api-facturacion-sv/internal/infrastructure/adapters/repositories"
	test "github.com/chainedpixel/api-facturacion-sv/tests"
)

func newReservedSequenceMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock: %v", err)
	}

	gormDB, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      db,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open gorm: %v", err)
	}

	return gormDB, mock
}

// releasedNumberArgs are the bind arguments GetOldestReleasedNumber must send: branch, DTE type, year, the RELEASED
// status, the "already registered" Hacienda code that is never reused and the LIMIT 1 added by First.
func releasedNumberArgs() []driver.Value {
	return []driver.Value{uint(1), "01", 2026, dte_documents.ReservationStatusReleased, dte_documents.HaciendaCodeAlreadyRegistered, 1}
}

var reservationColumns = []string{
	"id", "branch_id", "dte_type", "sequence_number", "year",
	"status", "document_id", "reserved_at", "confirmed_at",
	"released_at", "expires_at", "rejection_reason", "hacienda_code",
	"is_contingency", "contingency_document_id",
}

// TestReservedSequenceRepository_GetOldestReleasedNumber_QueryRules pins every rule of the reuse query, one subtest per
// rule, so removing or changing any of them breaks a test with a clear name. These rules are what keeps the control
// number sequence without gaps and without duplicates.
func TestReservedSequenceRepository_GetOldestReleasedNumber_QueryRules(t *testing.T) {
	test.TestMain(t)

	rules := map[string]string{
		"only RELEASED numbers of the branch, DTE type and year":                              `(?s)branch_id = \?.*dte_type = \?.*year = \?.*status = \?`,
		"numbers rejected by Hacienda are reusable, only already registered ones are skipped": `hacienda_code IS NULL OR hacienda_code <> \?`,
		"numbers owned by a persisted DTE (contingency) are never reused":                     `(?s)NOT EXISTS.*SELECT 1 FROM dte_details d.*JOIN dte_documents dd.*RIGHT\(d.control_number, 15\)`,
		"lowest number is filled first":                                                       `ORDER BY sequence_number ASC`,
	}

	for name, pattern := range rules {
		t.Run(name, func(t *testing.T) {
			gormDB, mock := newReservedSequenceMockDB(t)
			repo := repositories.NewReservedSequenceRepository(gormDB)

			mock.ExpectQuery(pattern).WithArgs(releasedNumberArgs()...).WillReturnError(gorm.ErrRecordNotFound)

			_, err := repo.GetOldestReleasedNumber(context.Background(), 1, "01", 2026)
			assert.NoError(t, err)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("the already registered code is 004", func(t *testing.T) {
		assert.Equal(t, "004", dte_documents.HaciendaCodeAlreadyRegistered)
	})

	t.Run("the old filter that left Hacienda rejections unused is gone", func(t *testing.T) {
		var captured string
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
			captured = actual
			return nil
		})))
		if err != nil {
			t.Fatalf("failed to create sqlmock: %v", err)
		}
		gormDB, err := gorm.Open(mysql.New(mysql.Config{Conn: db, SkipInitializeWithVersion: true}), &gorm.Config{})
		if err != nil {
			t.Fatalf("failed to open gorm: %v", err)
		}

		mock.ExpectQuery("").WithArgs(releasedNumberArgs()...).WillReturnError(gorm.ErrRecordNotFound)
		_, _ = repositories.NewReservedSequenceRepository(gormDB).GetOldestReleasedNumber(context.Background(), 1, "01", 2026)

		assert.NotEmpty(t, captured)
		assert.NotContains(t, captured, "hacienda_code = ''", "rejected numbers must not be excluded from reuse")
		assert.NotContains(t, captured, "released_at ASC", "the lowest number, not the oldest release, must be reused first")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestReservedSequenceRepository_GetOldestReleasedNumber_ReusesRejectedNumbers checks that a number rejected by
// Hacienda (e.g. 096) is returned for reuse and that "no rows" is surfaced as (nil, nil).
func TestReservedSequenceRepository_GetOldestReleasedNumber_ReusesRejectedNumbers(t *testing.T) {
	test.TestMain(t)

	t.Run("returns a number rejected by Hacienda", func(t *testing.T) {
		gormDB, mock := newReservedSequenceMockDB(t)
		repo := repositories.NewReservedSequenceRepository(gormDB)

		mock.ExpectQuery(`hacienda_code IS NULL OR hacienda_code <> \?`).
			WithArgs(releasedNumberArgs()...).
			WillReturnRows(sqlmock.NewRows(reservationColumns).AddRow(
				42, 1, "01", 1906, 2026,
				dte_documents.ReservationStatusReleased, nil, time.Now(), nil,
				time.Now(), nil, "DOCUMENTO NO CUMPLE CON NORMATIVA DE CUMPLIMIENTO", "096",
				false, nil,
			))

		result, err := repo.GetOldestReleasedNumber(context.Background(), 1, "01", 2026)
		assert.NoError(t, err)
		if assert.NotNil(t, result, "a number rejected by Hacienda must be reusable") {
			assert.Equal(t, uint(1906), result.SequenceNumber)
			assert.Equal(t, uint(42), result.ID)
		}
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("returns nil when no reusable released numbers exist", func(t *testing.T) {
		gormDB, mock := newReservedSequenceMockDB(t)
		repo := repositories.NewReservedSequenceRepository(gormDB)

		mock.ExpectQuery(`hacienda_code IS NULL OR hacienda_code <> \?`).
			WithArgs(releasedNumberArgs()...).
			WillReturnError(gorm.ErrRecordNotFound)

		result, err := repo.GetOldestReleasedNumber(context.Background(), 1, "01", 2026)
		assert.NoError(t, err, "ErrRecordNotFound must be surfaced as (nil, nil)")
		assert.Nil(t, result)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestReservedSequenceRepository_GetExpiredNonContingencyReservations_SkipsPersistedDocuments guards against
// releasing the control number of a document already stamped and saved whose reservation was never confirmed.
func TestReservedSequenceRepository_GetExpiredNonContingencyReservations_SkipsPersistedDocuments(t *testing.T) {
	test.TestMain(t)

	gormDB, mock := newReservedSequenceMockDB(t)
	repo := repositories.NewReservedSequenceRepository(gormDB)

	mock.ExpectQuery(`(?s)NOT EXISTS.*SELECT 1 FROM dte_details d.*RIGHT\(d.control_number, 15\)`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "branch_id", "dte_type", "sequence_number", "year",
			"status", "document_id", "reserved_at", "confirmed_at",
			"released_at", "expires_at", "rejection_reason", "hacienda_code",
			"is_contingency", "contingency_document_id",
		}))

	result, err := repo.GetExpiredNonContingencyReservations(context.Background())

	assert.NoError(t, err)
	assert.Empty(t, result)
	assert.NoError(t, mock.ExpectationsWereMet())
}

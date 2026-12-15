package wallet_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/httpx"
	"github.com/Ammarmyp/payments/internal/platform/logging"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
)

func TestTransferReturns201(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                40,
		"currency":              "USD",
	}, idemHeaders())
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d\nbody=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}

	var body struct {
		ID       string `json:"id"`
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
		Entries  any    `json:"entries"`
		Source   any    `json:"source_account_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v\nbody=%s", err, rec.Body.String())
	}
	if _, err := uuid.Parse(body.ID); err != nil {
		t.Fatalf("id: %v", err)
	}
	if body.Amount != 40 || body.Currency != "USD" {
		t.Fatalf("body = %#v", body)
	}
	if body.Entries != nil || body.Source != nil {
		t.Fatalf("leaked ledger internals: %#v", body)
	}

	assertBalance(t, h, src.ID, 60, "USD")
	assertBalance(t, h, dst.ID, 40, "USD")

	srcEntries := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+src.ID+"/entries", nil)
	dstEntries := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+dst.ID+"/entries", nil)
	if srcEntries.Code != http.StatusOK || dstEntries.Code != http.StatusOK {
		t.Fatalf("entries status src=%d dst=%d", srcEntries.Code, dstEntries.Code)
	}
	srcPage := decodeEntriesPage(t, srcEntries)
	dstPage := decodeEntriesPage(t, dstEntries)
	if !hasEntry(srcPage, "debit", 40, body.ID) {
		t.Fatalf("source missing debit entry: %#v", srcPage.Entries)
	}
	if !hasEntry(dstPage, "credit", 40, body.ID) {
		t.Fatalf("destination missing credit entry: %#v", dstPage.Entries)
	}
}

func TestTransferSourceMissingIs404(t *testing.T) {
	h := newAPIHandler(t)
	dst := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+uuid.New().String()+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestTransferSourceSystemAccountIs404(t *testing.T) {
	h := newAPIHandler(t)
	store := testStore(t)
	settlement, err := store.SystemAccount(t.Context(), wallet.SettlementAccount, "USD")
	if err != nil {
		t.Fatalf("SystemAccount: %v", err)
	}
	dst := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+settlement.ID.String()+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestTransferMalformedSourceIDIs404(t *testing.T) {
	h := newAPIHandler(t)
	dst := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/not-a-uuid/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestTransferRejectsInvalidAmount(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                0,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusUnprocessableEntity, "invalid_input", "amount")
}

func TestTransferRejectsCurrencyMismatch(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "ETB",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusUnprocessableEntity, "invalid_input", "currency")
}

func TestTransferRejectsSameAccount(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": src.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusUnprocessableEntity, "invalid_input", "destination_wallet_id")
}

func TestTransferDestinationMissingIs404(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": uuid.New().String(),
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestTransferDestinationSystemAccountIs404(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")
	store := testStore(t)
	settlement, err := store.SystemAccount(t.Context(), wallet.SettlementAccount, "USD")
	if err != nil {
		t.Fatalf("SystemAccount: %v", err)
	}

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": settlement.ID.String(),
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestTransferInsufficientFunds(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 50, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                51,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusUnprocessableEntity, "insufficient_funds", "")
	assertBalance(t, h, src.ID, 50, "USD")
	assertBalance(t, h, dst.ID, 0, "USD")
}

func TestTransferRejectsMalformedDestinationID(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": "not-a-uuid",
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusUnprocessableEntity, "invalid_input", "destination_wallet_id")
}

func TestTransferUnavailable(t *testing.T) {
	h := newAPIHandlerWithPayments(t, paymentStub{
		err: apperr.Wrap(apperr.Unavailable, "lock wait timed out", errors.New("55P03")),
	})
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusServiceUnavailable, "unavailable", "")
}

func TestTransferRetriesExhausted(t *testing.T) {
	h := newAPIHandlerWithPayments(t, paymentStub{
		err: apperr.Wrap(apperr.Unavailable, "retries exhausted", errors.New("40P01")),
	})
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusServiceUnavailable, "unavailable", "")
}

func TestTransferOutcomeUnknown(t *testing.T) {
	h := newAPIHandlerWithPayments(t, paymentStub{
		err: apperr.Wrap(apperr.OutcomeUnknown, "transaction outcome unknown", postgres.ErrOutcomeUnknown),
	})
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")

	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	}, idemHeaders())
	assertAPIError(t, rec, http.StatusInternalServerError, "outcome_unknown", "")
}

type paymentStub struct {
	err error
}

func (s paymentStub) CreatePayment(_ context.Context, _ wallet.CreatePaymentParams) (wallet.LedgerTransaction, bool, error) {
	return wallet.LedgerTransaction{}, false, s.err
}

func newAPIHandlerWithPayments(t *testing.T, payments wallet.PaymentCreator) http.Handler {
	t.Helper()
	store := testStore(t)
	svc := wallet.NewServiceWithPayments(store, payments)
	mux := http.NewServeMux()
	wallet.NewHandler(svc).Register(mux)
	mux.HandleFunc("/", httpx.NotFound)

	log, err := logging.New(logging.Options{
		Writer:  io.Discard,
		Service: "wallet",
		Version: "dev",
		Level:   slog.LevelInfo,
		Format:  logging.FormatJSON,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	return httpx.Chain(mux, httpx.RequestID, httpx.AccessLog(log), httpx.Recover(log))
}

func assertBalance(t *testing.T, h http.Handler, walletID string, amount int64, currency string) {
	t.Helper()
	rec := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+walletID+"/balance", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("balance status = %d\nbody=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode balance: %v", err)
	}
	if body.Amount != amount || body.Currency != currency {
		t.Fatalf("balance = {%d %s}, want {%d %s}", body.Amount, body.Currency, amount, currency)
	}
}

func hasEntry(page entriesPageBody, direction string, amount int64, txID string) bool {
	for _, e := range page.Entries {
		if e.Direction == direction && e.Amount == amount && e.TransactionID == txID {
			return true
		}
	}
	return false
}

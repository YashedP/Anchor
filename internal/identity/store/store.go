// Package store is identity storage: the only code that reads or writes the
// identity-owned tables (users, sessions, superseded_refresh_tokens,
// email_auth_challenges, auth_grants, and auth_identities).
//
// Product storage never names those tables. Where one change must span
// identity and product rows atomically, identity storage owns the
// transaction and runs a product-supplied TxHook inside it; where a product
// transaction must serialize with account deletion, it takes the account
// lock through UserRepository.LockUser or LockUserOwning.
package store

import (
	"context"
	"database/sql"

	"github.com/jmoiron/sqlx"
)

// TxHook is product-owned work that identity storage runs inside one of its
// own transactions, so a change spanning identity and product tables commits
// or rolls back as one. An error from RunInTx rolls the whole transaction
// back and is returned wrapped, so errors.Is still matches its sentinels.
type TxHook interface {
	RunInTx(ctx context.Context, tx *sqlx.Tx) error
}

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

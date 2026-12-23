package telemetry

import "context"

type bookkeepingKey struct{}

// WithoutStatementSpans returns a context whose database statements leave no
// span and take nothing from the span budget (WithSpanBudget); the budget
// counts them (SpanBudget.Bookkeeping). Use it for the app's own bookkeeping,
// such as a counter written after every request: those statements say nothing
// about the work, and they would use up the budget its own statements need.
func WithoutStatementSpans(ctx context.Context) context.Context {
	return context.WithValue(ctx, bookkeepingKey{}, true)
}

// isBookkeeping reports whether the context's statements leave no span, and
// counts the call when the unit of work has a budget.
func isBookkeeping(ctx context.Context) bool {
	if marked, _ := ctx.Value(bookkeepingKey{}).(bool); !marked {
		return false
	}

	if budget, ok := ctx.Value(spanBudgetKey{}).(*SpanBudget); ok {
		budget.bookkeeping.Add(1)
	}

	return true
}

// Bookkeeping reports how many database calls ran under WithoutStatementSpans:
// statements, and the begin and commit or rollback of their transactions.
func (b *SpanBudget) Bookkeeping() int64 {
	return b.bookkeeping.Load()
}

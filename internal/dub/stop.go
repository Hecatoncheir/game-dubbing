package dub

import "context"

type stopAfterUnitKey struct{}

// Проверяем запрос выхода только между результатами, которые можно использовать
// при следующем запуске. Сам контекст остаётся рабочим до повторного нажатия Q.
func nextUnit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	stop, _ := ctx.Value(stopAfterUnitKey{}).(<-chan struct{})
	select {
	case <-stop:
		return context.Canceled
	default:
		return nil
	}
}

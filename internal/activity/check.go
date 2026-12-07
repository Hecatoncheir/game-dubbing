package activity

import "context"

// Проверки при открытии меню передают ход чтения в интерфейс без записей в журнал.
type checkKey struct{}

func ObserveChecks(ctx context.Context, report func(string, float64)) context.Context {
	return context.WithValue(ctx, checkKey{}, report)
}

func CheckReporter(ctx context.Context) func(string, float64) {
	report, _ := ctx.Value(checkKey{}).(func(string, float64))
	return report
}

func CheckPoint(ctx context.Context, label string, fraction float64) {
	if report := CheckReporter(ctx); report != nil {
		report(label, fraction)
	}
}

// Дочерняя проверка занимает заданную долю текущего этапа.
func CheckRange(ctx context.Context, label string, start, end float64) context.Context {
	report := CheckReporter(ctx)
	if report == nil {
		return ctx
	}
	report(label, start)
	return ObserveChecks(ctx, func(detail string, fraction float64) {
		name := label
		if detail != "" {
			name += " · " + detail
		}
		report(name, start+(end-start)*fraction)
	})
}

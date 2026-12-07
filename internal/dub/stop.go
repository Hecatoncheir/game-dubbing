package dub

import (
	"context"

	"game-dubbing/internal/activity"
)

// Проверяем запрос выхода только между результатами, которые можно использовать
// при следующем запуске. Сам контекст остаётся рабочим до повторного нажатия Q.
func nextUnit(ctx context.Context) error {
	return activity.NextUnit(ctx)
}

package middleware

import (
	"log/slog"
	"net/http"
	"time"
)

// RequestLogger логирует каждый HTTP-запрос через slog.
//
// В отличие от канбана здесь НЕ используется chiMiddleware.NewWrapResponseWriter:
// обёртка встаёт между хендлером и http.ResponseController, а стриминг чата
// зависит от Flush и SetWriteDeadline. Цена — в логах нет статуса и размера
// ответа, поэтому статус пишет сам хендлер.
func RequestLogger() func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			next.ServeHTTP(w, r)

			slog.Info("http request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Duration("duration", time.Since(start)),
				slog.String("ip", r.RemoteAddr),
			)
		})
	}
}

package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go_ai_proxy_document_flow/internal/config"
	"go_ai_proxy_document_flow/internal/handler"
	"go_ai_proxy_document_flow/internal/middleware"

	"github.com/go-chi/chi/v5"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"
)

type App struct {
	router *chi.Mux
	cfg    *config.Config
}

func NewApp(cfg *config.Config) (*App, error) {
	authMw, err := middleware.NewAuthMiddleware(cfg.JWTPublicKeyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to init auth middleware: %w", err)
	}

	chatHandler := handler.NewChatHandler(cfg)

	r := chi.NewRouter()

	r.Use(middleware.RequestLogger())
	r.Use(chiMiddleware.Recoverer)
	// chiMiddleware.Timeout здесь нет намеренно: он отменяет контекст запроса
	// и оборвал бы длинную генерацию. Срок жизни запроса задаёт сам хендлер
	// (AI_TIMEOUT_SECONDS), потому что только он знает про upstream.

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status": "ok", "service": "ai-proxy"}`))
	})

	r.Group(func(r chi.Router) {
		r.Use(authMw.Handler)

		// Доступ у всех авторизованных сотрудников, без проверки ролей.
		r.Post("/spa/api/ai/chat", chatHandler.Chat())
	})

	return &App{router: r, cfg: cfg}, nil
}

func (a *App) Run() error {
	srv := &http.Server{
		Addr:    fmt.Sprintf(":%s", a.cfg.Port),
		Handler: a.router,
		// WriteTimeout не задаём: он считается от начала ответа и убил бы
		// поток на середине генерации. Дедлайн двигает сам хендлер на каждую
		// запись, а от медленных клиентов защищает ReadHeaderTimeout.
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Запускаем сервер в горутине
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("Ошибка старта HTTP-сервера", "error", err)
			os.Exit(1)
		}
	}()

	// Ожидаем сигналы ОС для graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("Получен сигнал завершения, начинаем graceful shutdown...")

	// Даем 5 секунд на завершение текущих запросов
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("ошибка при остановке сервера: %w", err)
	}

	slog.Info("HTTP-сервер успешно остановлен")
	return nil
}

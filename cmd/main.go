package main

import (
	"log/slog"
	"os"

	"go_ai_proxy_document_flow/internal/app"
	"go_ai_proxy_document_flow/internal/config"
	"go_ai_proxy_document_flow/internal/logger"
)

func main() {
	cfg := config.Load()

	logger.Setup(cfg.Env)

	application, err := app.NewApp(cfg)
	if err != nil {
		slog.Error("Can't initialize application", "error", err)
		os.Exit(1)
	}

	slog.Info("ИИ-прокси запускается", "port", cfg.Port, "model", cfg.AIModel)
	if err := application.Run(); err != nil {
		slog.Error("Ошибка старта HTTP-сервера", "error", err)
		os.Exit(1)
	}
}

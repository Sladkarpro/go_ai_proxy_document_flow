package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// writeError отдаёт ошибку в том же формате, что канбан и external api:
// {"error": "...", "code": "..."} — фронт уже умеет его читать.
// Отличие в том, что error здесь человекочитаемый: чат показывает текст
// сообщением в ленте, а не тостом со словарём кодов.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{
		"error": message,
		"code":  code,
	}); err != nil {
		slog.Error("Ошибка сериализации ответа", "error", err)
	}
}

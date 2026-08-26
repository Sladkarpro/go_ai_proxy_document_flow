package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"go_ai_proxy_document_flow/internal/config"
	"go_ai_proxy_document_flow/internal/middleware"
)

// writeDeadlineStep — запас на одну запись в клиента. Общий WriteTimeout у
// сервера выключен (иначе он рвёт длинный поток), дедлайн двигается покусочно.
const writeDeadlineStep = 60 * time.Second

// anthropicVersion — обязательный заголовок официального API Anthropic.
// Шлюзы, которые его эмулируют, требуют того же; остальные игнорируют.
const anthropicVersion = "2023-06-01"

type ChatHandler struct {
	cfg     *config.Config
	client  *http.Client
	limiter *rateLimiter
}

func NewChatHandler(cfg *config.Config) *ChatHandler {
	return &ChatHandler{
		cfg: cfg,
		// Без таймаута на клиенте: время жизни запроса задаёт контекст,
		// иначе http.Client оборвал бы и чтение потока.
		client:  &http.Client{},
		limiter: newRateLimiter(cfg.RateLimitPerMinute, time.Minute),
	}
}

// message — сообщение диалога. Content не разбирается: он бывает и строкой,
// и массивом частей (текст + картинки), а прокси до его содержимого нет дела.
type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
}

// upstreamRequest — формат Anthropic Messages API.
//
// Шлюз даёт два входа, и выбран не OpenAI-совместимый /chat/completions,
// а нативный /messages: первый не принимает картинки в base64 (по ссылке
// принимает, данными в теле — 400), а блоки Anthropic молча выбрасывает,
// из-за чего модель отвечает «картинки не вижу». Через /messages base64
// работает, и работает он для всех моделей шлюза, не только Claude.
type upstreamRequest struct {
	Model     string    `json:"model"`
	System    string    `json:"system,omitempty"`
	Messages  []message `json:"messages"`
	Stream    bool      `json:"stream"`
	MaxTokens int       `json:"max_tokens"`
}

// Chat проксирует диалог на LLM-шлюз.
//
// Тело запроса разбирается (оно маленькое и ему нельзя доверять), а тело
// ответа переливается клиенту как есть. Поэтому один и тот же код обслуживает
// и потоковый режим (SSE), и обычный JSON — прокси про это не знает.
func (h *ChatHandler) Chat() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := middleware.GetUser(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized", "Требуется авторизация")
			return
		}

		if h.cfg.AIAPIKey == "" {
			slog.Error("Запрос к ИИ без настроенного ключа", "user_id", user.ID)
			writeError(w, http.StatusServiceUnavailable, "ai_not_configured", "ИИ-помощник не настроен")
			return
		}

		if !h.limiter.allow(user.ID) {
			writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "Слишком много запросов, подождите минуту")
			return
		}

		req, err := h.decodeRequest(w, r)
		if err != nil {
			var invalid *invalidRequestError
			if errors.As(err, &invalid) {
				writeError(w, http.StatusBadRequest, invalid.code, invalid.message)
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_json", "Некорректный запрос")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), h.cfg.AITimeout)
		defer cancel()

		resp, err := h.callUpstream(ctx, req)
		if err != nil {
			// Клиент нажал «Стоп» или закрыл вкладку — это не ошибка сервиса.
			if errors.Is(err, context.Canceled) {
				return
			}
			slog.Error("Шлюз ИИ недоступен", "user_id", user.ID, "model", req.Model, "error", err)
			writeError(w, http.StatusBadGateway, "ai_unavailable", "ИИ-помощник недоступен, попробуйте позже")
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			// Тело ошибки пишем в лог целиком (в разумных пределах): без него
			// «400 от шлюза» не отладить — непонятно, дело в модели, в формате
			// сообщения или в размере запроса.
			detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			status, code, text := upstreamFailure(resp.StatusCode)
			slog.Error("Шлюз ИИ вернул ошибку",
				"user_id", user.ID,
				"model", req.Model,
				"upstream_status", resp.StatusCode,
				"code", code,
				"upstream_body", string(detail),
			)
			writeError(w, status, code, text)
			return
		}

		h.pipe(w, resp, user.ID, req)
	}
}

// pipe переливает ответ шлюза клиенту, сбрасывая буфер после каждого куска.
func (h *ChatHandler) pipe(w http.ResponseWriter, resp *http.Response, userID int64, req *chatRequest) {
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	// Отключаем буферизацию у nginx: иначе SSE доедет до браузера целиком в конце.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	buf := make([]byte, 8*1024)
	written := 0
	// Число порций — единственный способ увидеть в логе, что шлюз реально
	// стримит: при одной большой порции ответ пришёл целиком.
	chunks := 0

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			// Ошибку дедлайна игнорируем: если обёртка его не поддерживает,
			// поток всё равно должен идти.
			_ = rc.SetWriteDeadline(time.Now().Add(writeDeadlineStep))

			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				slog.Info("Клиент отключился до конца ответа", "user_id", userID, "bytes", written)
				return
			}
			written += n
			chunks++
			_ = rc.Flush()
		}

		if readErr != nil {
			if readErr != io.EOF {
				// Заголовки уже ушли, статусом не сообщить — отдаём событием.
				slog.Error("Поток от шлюза ИИ прервался", "user_id", userID, "bytes", written, "error", readErr)
				h.writeStreamError(w, rc, req.Stream)
			}
			slog.Info("Ответ ИИ отдан",
				"user_id", userID,
				"model", req.Model,
				"stream_requested", req.Stream,
				"upstream_type", contentType,
				"bytes", written,
				"chunks", chunks,
			)
			return
		}
	}
}

// writeStreamError сообщает об обрыве уже начатого ответа. В потоковом режиме
// это отдельное SSE-событие, чтобы фронт не принял его за очередной чанк.
func (h *ChatHandler) writeStreamError(w http.ResponseWriter, rc *http.ResponseController, stream bool) {
	if !stream {
		return
	}
	fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"Ответ ИИ оборвался, попробуйте ещё раз\"}}\n\n")
	_ = rc.Flush()
}

func (h *ChatHandler) callUpstream(ctx context.Context, req *chatRequest) (*http.Response, error) {
	body, err := json.Marshal(upstreamRequest{
		Model: req.Model,
		// Системный промпт задаём на сервере: присланный браузером пользователь
		// подменил бы его через devtools.
		System:    h.cfg.AISystemPrompt,
		Messages:  req.Messages,
		Stream:    req.Stream,
		MaxTokens: h.cfg.AIMaxTokens,
	})
	if err != nil {
		return nil, fmt.Errorf("сериализация запроса: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, h.cfg.AIBaseURL+"/messages", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("подготовка запроса: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// Ключ отдаём обоими способами сразу: перепродавцы доступа авторизуют
	// по-разному (apihost.one — Bearer, эмуляторы официального API — x-api-key),
	// а лишний заголовок ни один из них не смущает. Так смена шлюза остаётся
	// правкой .env и не требует пересборки.
	httpReq.Header.Set("Authorization", "Bearer "+h.cfg.AIAPIKey)
	httpReq.Header.Set("X-Api-Key", h.cfg.AIAPIKey)
	httpReq.Header.Set("Anthropic-Version", anthropicVersion)

	return h.client.Do(httpReq)
}

func (h *ChatHandler) decodeRequest(w http.ResponseWriter, r *http.Request) (*chatRequest, error) {
	var req chatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodySize)).Decode(&req); err != nil {
		// Без этой ветки перебор по размеру выглядел бы как «некорректный
		// запрос»: MaxBytesReader рвёт чтение посреди JSON.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, &invalidRequestError{
				code:    "payload_too_large",
				message: "Вложения слишком большие для одного сообщения",
			}
		}
		return nil, err
	}

	if len(req.Messages) == 0 {
		return nil, &invalidRequestError{code: "messages_required", message: "Пустой запрос"}
	}
	if len(req.Messages) > h.cfg.MaxMessages {
		return nil, &invalidRequestError{code: "context_limit_reached", message: "Слишком длинный диалог, начните новый чат"}
	}

	for _, m := range req.Messages {
		// system приходить не должен: промпт добавляет сервер.
		if m.Role != "user" && m.Role != "assistant" {
			return nil, &invalidRequestError{code: "invalid_role", message: "Некорректный запрос"}
		}
		if len(m.Content) == 0 {
			return nil, &invalidRequestError{code: "empty_message", message: "Пустое сообщение"}
		}
	}

	if req.Model == "" {
		req.Model = h.cfg.AIModel
	}
	if !h.cfg.AIAllowedModel[req.Model] {
		return nil, &invalidRequestError{code: "model_not_allowed", message: "Эта модель недоступна"}
	}

	return &req, nil
}

type invalidRequestError struct {
	code    string
	message string
}

func (e *invalidRequestError) Error() string {
	return e.code
}

// upstreamFailure переводит ответ шлюза в наш статус и текст.
//
// Отдельно важен 429: по документации apihost.one это «исчерпан баланс
// токенов», а не «слишком часто». Повторять такой запрос бессмысленно,
// поэтому пользователю нужен честный текст, а не «попробуйте позже».
func upstreamFailure(upstreamStatus int) (status int, code, text string) {
	switch upstreamStatus {
	case http.StatusUnauthorized, http.StatusForbidden:
		return http.StatusServiceUnavailable, "ai_not_configured", "ИИ-помощник не настроен: ключ шлюза отклонён"
	case http.StatusTooManyRequests:
		return http.StatusTooManyRequests, "ai_balance_exhausted", "Закончился баланс токенов ИИ, нужно пополнить"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return http.StatusBadRequest, "ai_bad_request", "Шлюз ИИ отклонил запрос"
	default:
		return http.StatusBadGateway, "ai_unavailable", "ИИ-помощник недоступен, попробуйте позже"
	}
}

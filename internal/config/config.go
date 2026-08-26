package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const defaultSystemPrompt = "Ты — ИИ-помощник сотрудников компании. " +
	"Отвечай по-русски, коротко и по делу. " +
	"Если не знаешь ответа — скажи об этом прямо, не придумывай факты."

type Config struct {
	Env              string
	Port             string
	JWTPublicKeyPath string

	// Шлюз LLM (apihost.one) — единственный upstream этого микросервиса.
	// BaseURL указывается без завершающего слэша, путь добавляет клиент.
	AIBaseURL      string
	AIAPIKey       string
	AIModel        string
	AIAllowedModel map[string]bool
	AISystemPrompt string
	AIMaxTokens    int
	AITimeout      time.Duration

	// Пределы на запрос. Фронт ограничивает контекст сам, но полагаться
	// на браузер нельзя: с валидным JWT можно прислать что угодно.
	MaxMessages int
	MaxBodySize int64

	// Ограничение частоты запросов на пользователя (окно — одна минута)
	RateLimitPerMinute int
}

func Load() *Config {
	// Пытаемся загрузить локальный .env файл, если он есть
	if err := godotenv.Load(); err != nil {
		slog.Warn("Предупреждение: .env файл не найден, используются системные переменные окружения")
	}

	c := &Config{
		Env:              getEnv("ENV", "local"),
		Port:             getEnv("SERVER_PORT", "8088"),
		JWTPublicKeyPath: getEnv("JWT_PUBLIC_KEY_PATH", "config/jwt/public.pem"),

		AIBaseURL:      strings.TrimRight(getEnv("AI_BASE_URL", "https://api.apihost.one/v1"), "/"),
		AIAPIKey:       getEnv("AI_API_KEY", ""),
		AIModel:        getEnv("AI_MODEL", "claude-sonnet-5"),
		AISystemPrompt: getEnv("AI_SYSTEM_PROMPT", defaultSystemPrompt),
		AIMaxTokens:    getEnvAsInt("AI_MAX_TOKENS", 4096),
		AITimeout:      time.Duration(getEnvAsInt("AI_TIMEOUT_SECONDS", 300)) * time.Second,

		MaxMessages: getEnvAsInt("AI_MAX_MESSAGES", 100),
		MaxBodySize: int64(getEnvAsInt("AI_MAX_BODY_BYTES", 10*1024*1024)),

		RateLimitPerMinute: getEnvAsInt("AI_RATE_LIMIT_PER_MINUTE", 20),
	}

	// Пустой AI_MODELS означает «разрешена только модель из AI_MODEL».
	c.AIAllowedModel = map[string]bool{c.AIModel: true}
	for _, model := range strings.Split(getEnv("AI_MODELS", ""), ",") {
		if model = strings.TrimSpace(model); model != "" {
			c.AIAllowedModel[model] = true
		}
	}

	if c.AIAPIKey == "" {
		slog.Warn("AI_API_KEY не задан — запросы к чату будут отвечать 503")
	}

	return c
}

func getEnv(key, fallback string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return fallback
}

func getEnvAsInt(key string, fallback int) int {
	valueStr := getEnv(key, "")
	if value, err := strconv.Atoi(valueStr); err == nil {
		return value
	}
	return fallback
}

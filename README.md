# go_ai_proxy_document_flow

Тонкий прокси между фронтом (`analytics_platform`) и LLM-шлюзом apihost.one.

Своего состояния нет: истории диалогов лежат в localStorage браузера, сервис
только проверяет JWT, подставляет системный промпт с ключом и переливает ответ
модели клиенту по мере генерации.

## Что делает

- `GET /healthz` — проверка живости, без авторизации.
- `POST /spa/api/ai/chat` — чат. Требует Bearer-токен Symfony (RS256),
  доступен всем авторизованным сотрудникам без проверки ролей.

Тело запроса — формат Anthropic Messages API: `{"messages": [...], "stream": true}`.
Ответ переливается как есть, поэтому при `stream: true` это SSE, иначе обычный JSON.

Наверху шлюза два входа, и выбран нативный `/v1/messages`, а не
OpenAI-совместимый `/v1/chat/completions`. Причина в картинках: второй принимает
их только по http-ссылке, а base64 в теле отвергает с 400, при этом блоки
Anthropic молча выбрасывает, и модель отвечает «картинки не вижу». Через
`/v1/messages` base64 работает, и работает для всех моделей шлюза, не только
для Claude.

Сервер сам решает три вещи, которые нельзя доверять браузеру: системный промпт,
список разрешённых моделей и пределы (длина диалога, размер тела, частота
запросов на пользователя).

## Запуск

Бинарник собирается на хосте, в контейнер он попадает томом — так же, как в
`go_kanban_service`.

```bash
cp .env.example .env          # и вписать AI_API_KEY
CGO_ENABLED=0 GOOS=linux go build -o main cmd/main.go
docker compose up -d
```

Контейнер живёт в сети `project-net` и наружу порт не пробрасывает: запросы
приходят от nginx фронта (`location ~ ^/spa/api/ai(/.*)?$` в
`analytics_platform/docker_env/nginx/config/default.conf`).

После пересборки бинарника достаточно `docker compose restart ai_proxy`.

## Про стриминг

Поток ломается от любой буферизации по дороге, поэтому:

- nginx для этого location идёт с `proxy_buffering off` и длинным
  `proxy_read_timeout` (не меньше `AI_TIMEOUT_SECONDS`);
- сервис отдаёт `X-Accel-Buffering: no` и делает `Flush` после каждого чанка;
- `WriteTimeout` у HTTP-сервера не задан — он считается от начала ответа и
  обрывал бы генерацию на середине; дедлайн двигается на каждую запись;
- в логирующем middleware нет обёртки над `ResponseWriter`: она встаёт между
  хендлером и `http.ResponseController` и ломает `Flush`.

Проверка на всё это — `TestChatStreamsChunksBeforeUpstreamFinishes`:

```bash
go test ./...
```

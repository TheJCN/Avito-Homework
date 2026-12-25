# TripGo — сервис управления поездками

Учебный проект курса **«Микросервисы на Go» (Авито × УрФУ)**. Итоговая версия объединяет четыре лабораторные работы: от HTTP API и PostgreSQL до двух транспортов, фоновой обработки координат и событийного взаимодействия.

![Go](https://img.shields.io/badge/Go-1.27.1-00ADD8?logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-pgx-4169E1?logo=postgresql&logoColor=white)
![gRPC](https://img.shields.io/badge/gRPC-Protobuf-244C5A)
![Kafka](https://img.shields.io/badge/Kafka-Redpanda-231F20?logo=apachekafka&logoColor=white)
![OpenTelemetry](https://img.shields.io/badge/OpenTelemetry-Grafana-F46800?logo=grafana&logoColor=white)

## Возможности

- Создание, получение и завершение поездки по REST и gRPC.
- Атомарное сохранение поездки и истории её статусов в PostgreSQL; один водитель не может иметь две активные поездки.
- Идемпотентность создания через HTTP-заголовок `Idempotency-Key`.
- Сохранение GPS-координат и чтение маршрута по времени; gRPC поддерживает фильтры from/to/limit.
- Фоновый запрос координат устаревших поездок через ограниченную очередь и пул воркеров; Push Service по gRPC.
- Публикация `trip.completed`, обработка команд Kafka с дедупликацией, DLQ для необрабатываемых записей.
- Метрики, трейсы, структурированные логи; Grafana и Jaeger.

## Архитектура

```mermaid
flowchart LR
    Client[Клиент] --> HTTP[HTTP API / chi]
    Client --> RPC[gRPC API]
    HTTP --> UC[Use cases]
    RPC --> UC
    Broker[(Kafka / Redpanda)] --> Consumer[Consumer команд]
    Consumer --> UC
    UC --> Domain[Домен поездки]
    UC --> Repo[Репозитории / транзакции]
    Repo --> DB[(PostgreSQL)]
    UC --> Producer[Producer событий]
    Producer --> Broker
    Consumer --> DLQ[DLQ]
    DB --> Scanner[Сканер]
    Scanner --> Q[Ограниченная очередь]
    Q --> Workers[Worker pool]
    Workers --> Push[Push Service / gRPC]
    UC -. телеметрия .-> OTel[OpenTelemetry Collector]
    Workers -.-> OTel
    Producer -.-> OTel
    Consumer -.-> OTel
    OTel --> Prom[Prometheus]
    OTel --> Jaeger[Jaeger]
    Prom --> Grafana[Grafana]
```

REST, gRPC и потребитель событий используют общие бизнес-сценарии. Протоколы и инфраструктурные детали остаются на внешних слоях. Подробнее: [эволюция архитектуры](docs/ARCHITECTURE.md).

## Стек

| Область | Технологии |
| --- | --- |
| Язык и сборка | Go 1.27.1+, Go Modules, Make |
| HTTP | net/http, chi, OpenAPI, oapi-codegen |
| Хранение | PostgreSQL, pgxpool, squirrel, goose |
| RPC и события | gRPC, protobuf, franz-go, Kafka-совместимый Redpanda |
| Наблюдаемость | OpenTelemetry, otelpgx, Prometheus, Jaeger, Grafana, slog |
| Качество | go test, gomock, httptest, race detector, goleak, golangci-lint |
| Окружение | Docker, tripgoctl, environment.toml; multi-stage Dockerfile |

## Быстрый запуск

### Требования

- Go версии из [go.mod](go.mod) или новее.
- Docker (запущенный daemon), `tripgoctl` из [материалов курса](https://github.com/course-go-autumn-2026/course/blob/main/homework/docs/environment.md), Make.
- Для генерации контрактов — protoc; для линтера — golangci-lint; для демонстрации — curl, jq, grpcurl и Redpanda Console.

```bash
git clone https://github.com/TheJCN/Avito-Homework.git
cd Avito-Homework
make environment   # PostgreSQL, Push Service, Redpanda, observability; создаёт .env
make migrate       # применяет миграции goose
make run           # HTTP + gRPC + фоновые обработчики
```

Окружение определяется [environment.toml](environment.toml). Адреса брокера, БД, Push Service и Grafana выводит `tripgoctl connect`. Если существующий кластер не совпадает с текущей конфигурацией, сначала диагностика `tripgoctl doctor`; не сбрасывайте чужие данные. При ручном подключении к отдельному учебному окружению используйте [пример конфигурации](.env.example), подставив реальные адреса.

| Проверка | Команда |
| --- | --- |
| Liveness | `curl -fsS localhost:8080/health` |
| Readiness (PostgreSQL) | `curl -fsS localhost:8080/ready` |
| gRPC reflection | `grpcurl -plaintext localhost:9091 list` |
| gRPC health | `grpcurl -plaintext -d '{"service":"tripgo.trip.v1.TripService"}' localhost:9091 grpc.health.v1.Health/Check` |

### Короткое демо

В отдельном терминале создайте поездку (для повторного запуска используйте новые UUID):

```bash
USER_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
DRIVER_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
KEY=$(uuidgen | tr '[:upper:]' '[:lower:]')
BODY=$(jq -n --arg user "$USER_ID" --arg driver "$DRIVER_ID" \
  '{user_id:$user,driver_id:$driver,start_point:{latitude:56.84,longitude:60.60},end_point:{latitude:56.85,longitude:60.62},price:1450}')
TRIP_ID=$(curl -fsS -X POST localhost:8080/api/v1/trips \
  -H 'Content-Type: application/json' -H "Idempotency-Key: $KEY" \
  -d "$BODY" | jq -r '.id')
curl -fsS "localhost:8080/api/v1/trips/$TRIP_ID" | jq
# Повтор с тем же ключом и BODY возвращает ту же поездку.
curl -fsS -X POST localhost:8080/api/v1/trips \
  -H 'Content-Type: application/json' -H "Idempotency-Key: $KEY" -d "$BODY" | jq
# Координаты доступны до завершения поездки.
POSITION=$(jq -n --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{coordinates:{latitude:56.845,longitude:60.61},recorded_at:$at}')
curl -fsS -X POST "localhost:8080/api/v1/trips/$TRIP_ID/positions" \
  -H 'Content-Type: application/json' -d "$POSITION" | jq
curl -fsS "localhost:8080/api/v1/trips/$TRIP_ID/positions" | jq
curl -fsS -X POST "localhost:8080/api/v1/trips/$TRIP_ID/finish" | jq
```

После завершения в Redpanda Console откройте `trip.events.v1`: событие имеет ключ ID поездки и тип `trip.completed`.

### API

| HTTP | gRPC | Назначение |
| --- | --- | --- |
| POST /api/v1/trips | CreateTrip | Создать |
| GET /api/v1/trips/{tripId} | GetTrip | Получить |
| POST /api/v1/trips/{tripId}/finish | FinishTrip | Завершить |
| POST /api/v1/trips/{tripId}/positions | AddPosition | Сохранить координату |
| GET /api/v1/trips/{tripId}/positions | ListPositions | Получить маршрут |

Контракты: [OpenAPI](contracts/openapi/trip-service.openapi.yaml), [Trip Service proto](contracts/proto/trip/v1/trip_service.proto), [Push Service proto](contracts/proto/push/v1/push.proto).

### Kafka

| Топик | Назначение | Ключ |
| --- | --- | --- |
| trip.events.v1 | trip.completed | trip_id |
| trip.commands.v1 | CreateTripCommand | driver_id |
| trip.commands.v1.dlq | Неподдающаяся обработке команда | Исходный ключ |

Consumer коммитит offset только после успешной обработки, обнаружения дубля или подтверждённой публикации в DLQ. Команда и запись `processed_commands` сохраняются атомарно. Подробнее о гарантиях и ограничениях — [архитектура](docs/ARCHITECTURE.md#lr4--grpc-и-kafka).

### Метрики и трейсы

```bash
make grafana-lr4
# Если Grafana работает на другом адресе:
make grafana-lr4 GRAFANA_URL=http://localhost:24300
```

Дашборд `/d/tripgo-lr4-observability` состоит из шести панелей: gRPC по статусам, p95 задержки, Kafka producer, время публикации, результаты обработки команд, лаг consumer group. В Jaeger доступны трейсы HTTP, SQL, gRPC и Kafka.

### Проверки и генерация

```bash
make generate        # OpenAPI, protobuf, mocks
make build
make test            # unit + race detector + coverage
make lint
make test-integration
```

Для интеграционных тестов необходим PostgreSQL с применёнными миграциями. Для теста Kafka используйте отдельное тестовое окружение и задайте `KAFKA_INTEGRATION_BROKERS` и `KAFKA_INTEGRATION_DATABASE_URL` (иначе этот тест пропускается). Тесты создают собственные записи и топики, не запускайте их в промышленной БД.

**Результаты итогового объединения (25.12.2026):** `make build`, `make test` (race detector), `make lint` (0 issues) прошли. На отдельном PostgreSQL 17 применены 7 миграций, последняя успешно откатилась и применилась повторно; пройдены интеграционные проверки репозитория и координат, в том числе повторное использование просроченного ключа. Kafka end-to-end проверялся в LR4; после объединения полный прогон Kafka и восстановление официального окружения не выполнялись. Генерация protobuf требует установленного protoc.

Сборка контейнера (окружение брокера, БД, Push и Collector запускается отдельно):

```bash
docker build -f deploy/Dockerfile -t trip-service .
```

Образ на scratch, процесс не root. Для запуска контейнера укажите в env адреса зависимостей, доступные **из контейнера**, а не localhost хоста. Остановить учебное окружение с сохранением данных: `tripgoctl environment stop`.

## Документация и история лабораторных

| Работа | Назначение | Материалы |
| --- | --- | --- |
| ЛР1 | HTTP API и PostgreSQL | [PR #1](https://github.com/TheJCN/Avito-Homework/pull/1) · [ТЗ](tasks/task1/README.md) |
| ЛР2 | Архитектура, тесты, observability | [PR #2](https://github.com/TheJCN/Avito-Homework/pull/2) · [ТЗ](tasks/task2/README.md) |
| ЛР3 | Координаты, очередь, worker pool | [PR #3](https://github.com/TheJCN/Avito-Homework/pull/3) · [ТЗ](tasks/task3/README.md) |
| ЛР4 | gRPC, Kafka и DLQ | [PR #4](https://github.com/TheJCN/Avito-Homework/pull/4) · [ТЗ](tasks/task4/README.md) |

- [Лабораторные работы: требования и реализация](docs/LABORATORY_WORKS.md)
- [Эволюция архитектуры: решения, компромиссы и отказы](docs/ARCHITECTURE.md)
- [DEVELOPMENT.md](DEVELOPMENT.md) — команды и конфигурация разработчика.
- [EXPLAIN-ANALYZE.md](EXPLAIN-ANALYZE.md) — результаты исследования SQL-плана.

## Структура репозитория

```text
cmd/trip-service/       # composition root: запуск и зависимости
contracts/              # OpenAPI и protobuf
api/                    # сгенерированный HTTP API
internal/domain/        # бизнес-модели и ошибки
internal/usecase/       # общие сценарии
internal/http/          # HTTP-адаптеры, middleware
internal/grpc/          # gRPC-адаптер
internal/consumer/      # обработка Kafka-команд
internal/repository/    # PostgreSQL
internal/worker/        # очередь и фоновый пул
internal/gateway/       # клиент Push Service
internal/infra/         # Kafka, транзакции, телеметрия
internal/generated/     # protobuf-генерация
migrations/             # goose Up/Down
grafana/                # дашборды
deploy/                 # Dockerfile
tasks/                  # исходные задания четырёх ЛР
docs/                   # документация итогового проекта
```

### Ограничения

Окружение учебное: plaintext gRPC/Kafka, нет промышленной авторизации. Producer публикует событие **после** коммита PostgreSQL: при сбое между этими операциями событие может потеряться. Transactional outbox не реализован. Очередь запросов GPS хранится в памяти и восстанавливается повторным сканированием состояния БД, не обеспечивает exactly-once для внешнего Push. См. подробный разбор решений в [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

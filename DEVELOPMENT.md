# Разработка TripGo

Актуальное окружение и быстрый старт описаны в [README.md](README.md).
Все команды выполняются из корня проекта в ветке main.

## Инструменты

Go версии из go.mod, Docker, tripgoctl, Make; для генерации — protoc, для линта — golangci-lint. Go-генераторы закреплены в go.mod. Сгенерированные типы вручную не редактируются.

```bash
make environment
make migrate
make run
```

`make generate` генерирует HTTP из OpenAPI, protobuf для gRPC и моки. `make build` собирает все пакеты, `make test` выполняет unit-тесты с race detector и покрытием, `make lint` проверяет стиль, `make test-integration` проверяет реальные PostgreSQL и брокер (Kafka-тест требует отдельных env переменных, см. README).

## Конфигурация

[.env.example](.env.example) содержит безопасные локальные примеры. Используйте адреса из tripgoctl connect. Не коммитьте .env, .tripgo и IDE-данные.

| Группа | Переменные |
| --- | --- |
| API | HTTP_ADDR, GRPC_ADDR, HTTP_*_TIMEOUT, SHUTDOWN_TIMEOUT, LOG_LEVEL |
| PostgreSQL | DATABASE_URL, DATABASE_MAX_CONNS, DATABASE_MIN_CONNS, DATABASE_CONNECT_TIMEOUT, DATABASE_QUERY_TIMEOUT, DATABASE_MAX_CONN_LIFETIME |
| Idempotency | IDEMPOTENCY_KEY_TTL (по умолчанию 24h) |
| GPS | POSITION_STALE_AFTER, POSITION_CHECK_INTERVAL, POSITION_WORKERS, POSITION_QUEUE_SIZE |
| Push | PUSH_GRPC_ADDR, PUSH_REQUEST_TIMEOUT |
| Kafka | BROKER_BROKERS, TRIP_EVENTS_TOPIC, TRIP_COMMANDS_TOPIC, TRIP_COMMANDS_DLQ_TOPIC, CONSUMER_GROUP, KAFKA_IO_TIMEOUT |
| OTel | OTEL_SERVICE_NAME, OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_PROTOCOL, OTEL_TRACES_SAMPLER |

`make migrate-down` откатывает последнюю миграцию; выполнять только на своей тестовой базе. Остановка окружения: `tripgoctl environment stop`, не сбрасывайте существующий кластер без резервной копии и необходимости.

Подробнее: [четыре лабораторные](docs/LABORATORY_WORKS.md), [архитектура, отказы и компромиссы](docs/ARCHITECTURE.md).

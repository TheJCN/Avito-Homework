# Разработка микросервисов на Go

Материалы курса: лабораторные работы и лекции.

| Что | Где |
|---|---|
| Лабораторные работы, документация, контракты | [`homework/`](homework/) |
| Слайды и записи занятий | [`lectures-and-practice/`](lectures-and-practice/) |

## С чего начать

1. [`homework/README.md`](homework/README.md) — какой сервис строим, дорожная
   карта по работам, стек и правила игры.
2. [`homework/docs/getting-started.md`](homework/docs/getting-started.md) — что
   сделать до первой работы: завести репозиторий, поднять окружение, поставить
   инструменты.
3. [`course-go-autumn-2026/template`](https://github.com/course-go-autumn-2026/template)
   — форкаете себе, там и работаете.

Все пять работ делаются в одном репозитории, каждая следующая продолжает
предыдущую.

## Что где искать дальше

| Вопрос | Файл |
|---|---|
| Как оценивают, как проходит защита, что со сроками | [`homework/docs/grading.md`](homework/docs/grading.md) |
| Что за домен, откуда взялись поездки и координаты | [`homework/docs/domain.md`](homework/docs/domain.md) |
| Какие требования действуют во всех работах | [`homework/docs/conventions.md`](homework/docs/conventions.md) |
| Как поднять окружение и откуда брать адреса | [`homework/docs/environment.md`](homework/docs/environment.md) |
| Какие ручки, события и таблицы зафиксированы | [`homework/contracts/`](homework/contracts/) |

## Вторая лабораторная

Ветка `lr2` содержит сервис поездок с разделением на слои, тестами и
OpenTelemetry. Окружение, генерация кода и все проверки запускаются из корня
репозитория. Подробная инструкция: [DEVELOPMENT.md](DEVELOPMENT.md).

## Архитектура сервиса

Сервис разделён на слои: `internal/domain` содержит правила поездки и ошибки,
`internal/usecase` выполняет сценарии создания, получения и завершения поездки,
`internal/http` принимает HTTP-запросы, а `internal/repository` работает с
PostgreSQL. `internal/infra` содержит технические части: транзакции и
телеметрию.

Зависимости направлены внутрь: HTTP и репозиторий используют usecase, usecase
использует домен, а домен не знает про транспорт, базу данных и OpenTelemetry.
Интерфейсы лежат у потребителя зависимости: так usecase сам описывает, какие
методы репозитория и транзакции ему нужны. Все конкретные реализации собираются
в `cmd/trip-service/main.go`.

Основные команды:

```sh
make generate
make environment
make migrate
make run
make lint
make test
make test-integration
```

HTTP-метрики, трейсы и структурированные логи экспортируются через
OpenTelemetry. В окружение входят PostgreSQL и observability-стек с Grafana и
Jaeger. Логи содержат `service`, `trace_id` и `span_id`, когда запрос связан с
активным span.

## Опрос устаревших поездок

Маршрут поездки сохраняется через `POST /api/v1/trips/{tripId}/positions` и
читается через `GET /api/v1/trips/{tripId}/positions`. Фоновый опрос устроен
так:

```text
PostgreSQL → сканер → ограниченная очередь → worker pool → Push Service
```

Сканер раз в `POSITION_CHECK_INTERVAL` выбирает активные поездки, по которым не
было координат дольше `POSITION_STALE_AFTER`. Очередь вмещает
`POSITION_QUEUE_SIZE` задач, одновременно Push Service вызывают
`POSITION_WORKERS` воркеров. Каждый вызов ограничен `PUSH_REQUEST_TIMEOUT`.
Адрес учебной gRPC-заглушки задаётся через `PUSH_GRPC_ADDR`, его заполняет
`tripgoctl`. Клиент `PushService/SendPush` переиспользует одно соединение.
HTTP-транспорт исходящего Push удалён; старого `PUSH_HTTP_URL` недостаточно.
Для локальной учебной заглушки используется plaintext gRPC.

Постановка неблокирующая. Если поездка уже ожидает или обрабатывается, повторная
задача не создаётся. Если очередь заполнена, задача отбрасывается, пишется
предупреждение и увеличивается метрика с результатом `dropped`; следующий тик
снова обнаружит поездку. При получении координаты ожидающая задача отменяется.

При остановке сервис завершает входящие HTTP- и gRPC-запросы, затем останавливает
сканер и дорабатывает очередь в пределах `SHUTDOWN_TIMEOUT`. После этого
закрываются соединения Push Service, PostgreSQL и экспорт телеметрии.

Метрики пула имеют префиксы `tripgo.stale_checks`,
`tripgo.position_requests` и `tripgo.positions.saved`. В Jaeger вызов Push
Service отображается отдельным клиентским gRPC-спаном, а обработка задачи связана со спаном
сканирования через span link.

## ЛР4: gRPC и окружение

Окружение из корневого `environment.toml` включает PostgreSQL, наблюдаемость, Push и Redpanda.
Из корня выполни `make environment`, `make migrate`, затем `make run`.
Если `tripgoctl` сообщает о несовпадении идентификатора существующего кластера, не сбрасывай
кластер с данными старых работ до проверки `tripgoctl doctor`.

HTTP остаётся на `HTTP_ADDR`, gRPC слушает `GRPC_ADDR` (в примере `:9091`).
Для генерации установи `protoc` (на macOS: `brew install protobuf`) и запусти
`make generate`. Версии Go-плагинов закреплены в `go.mod`.

| RPC | Операция |
| --- | --- |
| `CreateTrip` | Создать поездку |
| `GetTrip` | Получить поездку |
| `FinishTrip` | Завершить поездку |
| `AddPosition` | Добавить координаты |
| `ListPositions` | Получить координаты; необязательные границы `from`/`to` включительны, `limit=0` без ограничения |

Валидация → `INVALID_ARGUMENT`, отсутствующая поездка → `NOT_FOUND`, завершённая
поездка → `FAILED_PRECONDITION`, занятый водитель → `ALREADY_EXISTS`, неожиданная ошибка → `INTERNAL`.
Контракт поддерживает reflection и gRPC health check:

```bash
grpcurl -plaintext localhost:9091 list
grpcurl -plaintext -d '{"service":"tripgo.trip.v1.TripService"}' localhost:9091 grpc.health.v1.Health/Check
```

Исходящий Push использует неизменённый контракт курса. В логах воркера и
метрике `rpc.client.duration` видны отдельные статусы `UNAVAILABLE`,
`DEADLINE_EXCEEDED` и `RESOURCE_EXHAUSTED`. Kafka-обработчики настроены ниже.

### Kafka: события, команды и DLQ

| Топик (по умолчанию) | Назначение | Ключ |
| --- | --- | --- |
| trip.events.v1 | JSON-событие trip.completed | trip_id |
| trip.commands.v1 | JSON-команда CreateTripCommand; группа trip-service | driver_id |
| trip.commands.v1.dlq | Оригинальные ключ и тело необрабатываемой команды | Исходный ключ |

Producer добавляет заголовки event_type, event_id и content-type. Consumer не
создаёт топики. Заполните BROKER_BROKERS адресами среды; KAFKA_IO_TIMEOUT
ограничивает отдельный запрос. Для ручной проверки используйте Redpanda Console,
ссылку выводит tripgoctl connect. Транспорт работает без TLS в локальной учебной среде.

Consumer обрабатывает записи каждой партиции по порядку, максимум четыре
партиции параллельно. Обновление inbox processed_commands и создание поездки
выполняются одной транзакцией; повторный command_id ничего не создаёт.
Оффсет подтверждается после транзакции, распознанного дубля или подтверждённой
публикации в DLQ. Если DLQ или коммит недоступны, оффсет не перескакивает запись:
consumer переподключается с последнего подтверждённого оффсета. В самом обработчике
нет повторных попыток; возможна повторная доставка от брокера, в том числе дубль DLQ
при сбое между отправкой в DLQ и коммитом оффсета.

К исходной записи в DLQ добавляются заголовки dlq.reason, dlq.error,
dlq.original_topic, dlq.original_partition, dlq.original_offset и dlq.occurred_at.
Полезная нагрузка команды не пишется в лог. Метрики показывают время публикации,
исходы published/consumed и лаг группы. Контекст трассировки переносится через
Kafka-заголовки W3C TraceContext.

Завершение поездки фиксируется в PostgreSQL до публикации. При падении процесса
между этими шагами или недоступности брокера событие может потеряться; при
таймауте подтверждения результат публикации может быть неизвестен. HTTP/gRPC
при этом сохраняют успешный результат завершения. Transactional outbox не входит
в эту лабораторную.

Интеграционный тест: после миграций на отдельной PostgreSQL установите
KAFKA_INTEGRATION_BROKERS и KAFKA_INTEGRATION_DATABASE_URL для тестового окружения
и запустите `go test -race -tags=integration ./internal/infra/kafka`.

### Минимальная наблюдаемость

Используется готовый стек ЛР4: сервис отправляет метрики и трейсы по OTLP в
OpenTelemetry Collector, Prometheus собирает метрики, Grafana показывает их,
а трейсы доступны в Jaeger. Отдельные контейнеры не нужны.

1. Запусти окружение и сервис: `make environment`, `make migrate`, `make run`.
2. Импортируй дашборд: `make grafana-lr4`. Если адрес другой, передай
   `GRAFANA_URL=http://localhost:<порт>`; адрес показывает `tripgoctl connect`.
3. Открой `/d/tripgo-lr4-observability` на том же адресе Grafana.

Дашборд использует источник `prometheus` из официального окружения. На нём
видны входящие и исходящие gRPC-вызовы по статусам, p95 задержки, результаты
Kafka producer и consumer, DLQ и лаг группы. Серии появляются после вызовов
и обработки команд: дай Collector и Prometheus собрать несколько точек.

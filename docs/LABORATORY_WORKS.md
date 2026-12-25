# Лабораторные работы TripGo

Документ сопоставляет задания курса и итоговый код. Каждая работа развивает предыдущую, а не создаёт независимый сервис. Ветки и PR сохранены как исторические контрольные точки. Итоговое приложение находится в main.

## LR1 — HTTP API и PostgreSQL

[Задание](../tasks/task1/README.md) · [PR #1](https://github.com/TheJCN/Avito-Homework/pull/1)

**Требования:** API-first, OpenAPI-генерация, HTTP сервер chi с таймаутами и graceful shutdown; конфигурация из env; PostgreSQL и goose; транзакционный менеджер и репозитории; создание, получение и завершение поездок с корректными ошибками; health/readiness.

**Реализация:**
- Контракт `contracts/openapi/trip-service.openapi.yaml` и generated API `api/api.gen.go`.
- Миграции trips и trip_status_history. Ограничения координат, неотрицательной цены и согласованности статусов; частичный unique index на driver_id для активных поездок.
- Пул pgxpool; SQL с параметрами, squirrel; транзакционный менеджер из `internal/infra/postgres/transaction` передаёт транзакцию через context.
- Создание поездки и истории — единая транзакция. Завершение защищено блокировкой строки.
- Liveness `/health`; readiness `/ready` проверяет БД. Ошибки выдаются как Problem Details.
- Бонус: HTTP Idempotency-Key, сохранение хэша запроса, 200 для повтора и 409 для отличающегося тела; TTL по умолчанию 24h, настраивается. Docker multi-stage со scratch и непривилегированным пользователем сохранён при слиянии.

**Проверка:** корректный POST → 201; повтор ключа → 200; другой payload с тем же ключом → 409; два активных заказа для одного водителя → конфликт; завершение и повтор → 200/409; проверка отката транзакции, миграций и readiness.

## LR2 — Архитектура, качество кода и observability

[Задание](../tasks/task2/README.md) · [PR #2](https://github.com/TheJCN/Avito-Homework/pull/2)

**Требования:** домен, usecase, транспорт и инфраструктура; интерфейсы внешних зависимостей у потребителя и ручная DI в main; единый маппинг ошибок; линтер; unit, HTTP и интеграционные тесты; логи, метрики, трассировка OTel.

**Реализация:**
- `internal/domain/trip` — модель и правила; нет зависимости от HTTP/pgx.
- `internal/usecase/trip/{create,get,finish}` — бизнес-сценарии. Репозитории и транзакции описаны интерфейсами в contract.go.
- `internal/http` — роутер, адаптеры, middleware и единое преобразование доменных ошибок в HTTP.
- `cmd/trip-service/main.go` — composition root; зависимости собираются явно.
- `.golangci.yml`, `make lint`, `make test`, `make test-integration`; gomock, httptest, PostgreSQL integration tests.
- OpenTelemetry, otelpgx, бизнес-метрики, корреляция structured logs через trace_id/span_id; дашборды Grafana.
- Ранее сданные HTTP-контракты сохраняются, домен независим от транспорта. Отдельные скриншоты метрик находятся в PR2.

**Проверка:** сценарии домена и usecase с моками; HTTP-коды через httptest; rollback на реальной БД; race detector; просмотр Jaeger и Grafana после запросов.

## LR3 — Координаты, очередь и worker pool

[Задание](../tasks/task3/README.md) · [PR #3](https://github.com/TheJCN/Avito-Homework/pull/3)

**Требования:** миграции last_position_at/trip_positions; HTTP сохранения координат и маршрута; поиск устаревших активных поездок одним SQL; сканер с тикером; ограниченная очередь, фиксированные воркеры, дедупликация и отмена; HTTP Push Service с таймаутом (в LR4 транспорт меняется на gRPC); метрики; race/goleak.

**Реализация:**
- `migrations/00004_trip_positions.sql`, `internal/repository/position`, usecase position/{create,list}. Вставка точки и обновление last_position_at — в одной транзакции.
- `FindStale` в репозитории trip, миграция частичного индекса 00005. Сортировка по последней активности и ID; ограничение объёма выборки.
- `internal/worker/positions`: периодический сканер, очередь фиксированной ёмкости, worker pool, дедупликация заданий по trip ID и отмена по новой координате.
- Push gateway за интерфейсом; таймаут каждого вызова. Ошибка и паника одного задания не ломают весь пул. При заполненной очереди запись отбрасывается, следующий скан снова обнаружит устаревшую поездку.
- Управляемое завершение по общему дедлайну и метрики очереди/обработки; подменяемый тикер, тесты конкурентности.

**Проверка:** при отсутствии координат Push получает REQUEST_POSITION; при свежих координатах — нет. Тесты проверяют заполнение очереди, число воркеров, дедупликацию, отмену, panic recovery, остановку. Исторический прогон PR3: 200 активных поездок, 1,47 с на SIGTERM при 2-секундном лимите. [EXPLAIN ANALYZE](../EXPLAIN-ANALYZE.md): 50 000 поездок (30 000 активных), 200 строк через индекс, 0,126 мс SQL execution time; это не end-to-end latency и не промышленный benchmark.

## LR4 — gRPC и события

[Задание](../tasks/task4/README.md) · [PR #4](https://github.com/TheJCN/Avito-Homework/pull/4)

**Требования:** protobuf-контракт и генерация; все пять RPC над прежними usecase; health, reflection, единый маппинг ошибок и корректный shutdown; перевод Push на gRPC; событие завершения, команда создания, DLQ и метрики.

**Реализация:**
- `contracts/proto`, `internal/generated`, `internal/grpc/trip`: CreateTrip, GetTrip, FinishTrip, AddPosition, ListPositions; HTTP сохранён.
- `internal/gateway/push`: gRPC-клиент с переиспользуемым соединением и deadline. Бизнес-сценарии не зависят от протокола Push.
- `internal/infra/kafka/producer.go` и finish/publish.go: событие trip.completed после фиксации PostgreSQL, ключ trip_id, заголовки event_id/event_type/content-type и trace context.
- `internal/consumer/tripcommands` и `internal/repository/commands`: command_id записывается в processed_commands в той же транзакции, что создание поездки; повтор не создаёт дубль. Ключ команды driver_id.
- Ручной commit; последовательность внутри партиции, параллелизм между партициями; DLQ с исходным ключом и телом, причинами и координатами исходной записи. При недоступной DLQ offset не перескакивает запись.
- Метрики gRPC и Kafka, сквозной trace context, дашборд из 6 панелей и make grafana-lr4 — дополнительные работы.

**Проверка:** HTTP/gRPC parity, reflection, правильное событие, повтор команды, битая команда → DLQ, следующая валидная запись на той же партиции, лаг 0, shutdown. Интеграционный тест TestKafkaTripFlow использует отдельный брокер и PostgreSQL. Отдельно в исторической проверке при паузе брокера finish завершал поездку и возвращал успех с ошибкой публикации в логе; это намеренный компромисс.

## Материалы для защиты

| Что показать | Где |
| --- | --- |
| Четыре этапа работ, комментарии и историю | [Список PR](https://github.com/TheJCN/Avito-Homework/pulls?q=is%3Apr) |
| Контракты и запуск | [README](../README.md), contracts/, environment.toml, Makefile |
| Эволюция и решения | [ARCHITECTURE.md](ARCHITECTURE.md) |
| Тесты | *_test.go, команда make test, make test-integration, make lint |
| Работа при нагрузке и сбоях | PR3, PR4, EXPLAIN-ANALYZE.md, Grafana и Redpanda Console |

На защите следует различать проверенные в учебном окружении результаты, результаты отдельных исторических прогонов и ограничения. Скриншот DLQ из Redpanda Console — артефакт, который требуется по ТЗ LR4; его следует снять из запущенного тестового окружения, а не рисовать вручную.

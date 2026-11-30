# EXPLAIN ANALYZE для `FindStale`

План получен на PostgreSQL 17.7 с миграциями проекта и тестовым набором из `TestRepositoryFindStaleUsesIndex`. В наборе 50 000 поездок, из них 30 000 активных. Порог поиска устаревших поездок — 60 секунд.

## План выполнения

```text
Incremental Sort (actual time=0.095..0.105 rows=200 loops=1)
  Sort Key: (COALESCE(last_position_at, started_at)), id
  Presorted Key: (COALESCE(last_position_at, started_at))
  Full-sort Groups: 1  Sort Method: quicksort  Average Memory: 28kB  Peak Memory: 28kB
  Pre-sorted Groups: 1  Sort Method: quicksort  Average Memory: 35kB  Peak Memory: 35kB
  ->  Index Scan using trips_active_stale_position_idx on trips (actual time=0.008..0.042 rows=200 loops=1)
        Index Cond: (COALESCE(last_position_at, started_at) < (now() - '00:01:00'::interval))
Planning Time: 0.073 ms
Execution Time: 0.126 ms
```

PostgreSQL выбрал 200 поездок через частичный индекс `trips_active_stale_position_idx`. Индекс даёт порядок по `COALESCE(last_position_at, started_at)`, а `Incremental Sort` досортировывает строки с одинаковым временем по `id`. [Миграция индекса](migrations/00005_trips_stale_position_index.sql)

## Воспроизведение

Интеграционный тест `TestRepositoryFindStaleUsesIndex` прошёл на той же базе. Для повторной проверки на запущенном PostgreSQL с применёнными миграциями выполни из корня проекта следующую команду.

```bash
(
  set -a
  . ./.env
  go test -tags=integration -run '^TestRepositoryFindStaleUsesIndex$' \
    -count=1 -v ./internal/repository/trip
)
```

Тест выводит собственный план с именем `trips_coalesce_idx`, которое PostgreSQL присваивает копии индекса во временной таблице. [Интеграционный тест](internal/repository/trip/repository_integration_test.go)

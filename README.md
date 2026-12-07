<!-- README.md -->

# YooKassa Payment Gateway

![banner](docs/banner.avif)

![Latest Release](https://img.shields.io/github/v/release/TupiNUMBooR/yookassa-gateway)
![Release Date](https://img.shields.io/github/release-date/TupiNUMBooR/yookassa-gateway)
![Build](https://img.shields.io/github/actions/workflow/status/TupiNUMBooR/yookassa-gateway/release.yml?label=build&logo=githubactions)

![Top Lang](https://img.shields.io/github/languages/top/TupiNUMBooR/yookassa-gateway?logo=go)
![License](https://img.shields.io/github/license/TupiNUMBooR/yookassa-gateway)

[GitHub](https://github.com/TupiNUMBooR/yookassa-gateway) | [GHCR](https://github.com/users/TupiNUMBooR/packages/container/package/yookassa-gateway)

Легковесный автономный платёжный шлюз для ЮKassa. Go, SQLite, автоматическое отслеживание платежей и HTTP-колбэки. Без внешних БД, брокеров сообщений, публичного IP и входящих вебхуков.

- 📦 Размер Docker-образа: ~5 МБ.
- 🪶 Потребление оперативной памяти: ~10 МБ.

```mermaid
sequenceDiagram
    participant A as Приложение
    participant G as Gateway
    participant Y as ЮKassa
    A->>G: POST /payments
    G->>Y: Создание платежа
    Y-->>G: Платёж
    G-->>A: Ссылка на оплату
    loop До завершения платежа
        G->>Y: Проверка статуса
        Y-->>G: Статус платежа
    end
    G->>A: HTTP Callback
    A-->>G: 2xx
```

## Использование

Сервис поставляется в виде готового Docker-образа и не требует установки дополнительных зависимостей.

Для запуска необходимы Docker и Docker Compose.
[Инструкция по установке Docker](https://docs.docker.com/get-docker/).

Создайте файл `compose.yml`:

```yaml
services:
  yookassa-gateway:
    image: ghcr.io/tupinumboor/yookassa-gateway:latest
    restart: unless-stopped
    env_file: .env
    environment:
      YOOKASSA_RETURN_URL: https://example.com/thanks
      YOOKASSA_CALLBACK_URL: http://app:8080/events/payment
    volumes:
      - ./data:/data
```

Рядом создайте файл `.env`:

```dotenv
# Обязательные
YOOKASSA_SHOP_ID=your-shop-id
YOOKASSA_SECRET_KEY=your-secret-key

# Необязательные (значения по умолчанию)
DEBUG_LOGS=false
YOOKASSA_API_URL=https://api.yookassa.ru/v3
```

`YOOKASSA_RETURN_URL` — HTTPS-адрес возврата пользователя после оплаты.
`YOOKASSA_CALLBACK_URL` — HTTP или HTTPS-адрес для результата платежа.
После изменения настроек и перезапуска шлюз использует новые адреса для повторных запросов и ожидающих колбэков.

Запустите сервис:

```sh
docker compose up -d
```

API доступен по адресу `http://yookassa-gateway:8080` внутри сети Docker.

- API не имеет авторизации. Используйте только в доверенной сети.
- `./data` содержит базу данных. Сохраняйте её при обновлениях и используйте один экземпляр сервиса на директорию.

## API

### Создание платежа

`POST /payments`

```sh
curl -X POST http://yookassa-gateway:8080/payments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: 550e8400-e29b-41d4-a716-446655440000' \
  -d '{
    "amount": "79.00",
    "description": "Покупка",
    "metadata": {"order_id": "123"}
  }'
```

| Поле | Описание |
| --- | --- |
| amount | Положительная сумма, два знака после точки |
| currency | Валюта платежа, по умолчанию RUB |
| description | Описание платежа |
| metadata | Необязательный JSON клиента, возвращаемый в колбэке и не передаваемый в ЮKassa |

Используйте уникальный `Idempotency-Key` для каждой покупки и сохраняйте его при повторных запросах, в том числе после ошибок и таймаутов. Шлюз также сохраняет этот ключ в метаданных платежа ЮKassa (`idempotency_key`).

Пример ответа:

```json
{
  "payment_id": "yookassa-uuid",
  "payment_url": "https://yoomoney.ru/...",
  "status": "pending"
}
```

`payment_url` — ссылка на оплату, если требуется подтверждение.

| HTTP | Описание |
| --- | --- |
| 2xx | Успешный запрос |
| 4xx | Ошибка запроса |
| 5xx | Ошибка сервиса или ЮKassa |

Пример ошибки:

```json
{
  "error": "Service Unavailable",
  "upstream_status": 503
}
```

### Колбэк

При получении статуса `succeeded` или `canceled` сервис отправляет POST-запрос на текущий `YOOKASSA_CALLBACK_URL`:

```json
{
  "idempotency_key": "550e8400-e29b-41d4-a716-446655440000",
  "request": {
    "amount": "79.00",
    "currency": "RUB",
    "description": "Покупка",
    "metadata": {"order_id": "123"}
  },
  "payment": {
    "id": "yookassa-uuid",
    "status": "succeeded",
    "paid": true,
    "test": false,
    "amount": {"value": "79.00", "currency": "RUB"}
  }
}
```

`payment` содержит полный оригинальный ответ ЮKassa (в примере сокращён).

Для надёжной доставки сервис повторяет колбэк до получения `2xx`. Используйте `idempotency_key` для защиты от повторной обработки.

## Гарантии

- Идемпотентное создание платежей.
- Сохранение состояния при перезапусках.
- Отслеживание платежей до окончательного статуса.
- Повторная доставка колбэков до подтверждения.

package kafka

import (
	"time"

	"github.com/baibeicha/flecta/broker"
)

// policy — эффективная политика повторов и DLQ одной подписки.
type policy struct {
	// topic — топик подписки (он же исходный топик сообщений).
	topic string
	// retryTopic — куда публикуются повторы: topic+RetrySuffix.
	retryTopic string
	// dlqTopic — куда уходит сообщение после исчерпания повторов.
	dlqTopic string
	// retries — сколько повторов сделать до DLQ.
	retries int
	// delay — пауза перед публикацией повтора.
	delay time.Duration
}

// outcome — решение по сообщению, обработка которого завершилась ошибкой.
type outcome struct {
	// msg — сообщение, которое нужно опубликовать; его Topic — топик
	// публикации (retryTopic или dlqTopic).
	msg broker.Message
	// delay — пауза перед публикацией.
	delay time.Duration
	// dlq — сообщение уходит в dead-letter топик, а не в retry-топик.
	dlq bool
	// drop — сообщение не переопубликовывается: DLQ для этого топика
	// запрещён (сам топик — DLQ-топик), решение логирует вызывающий.
	drop bool
}

// fail решает судьбу сообщения после ошибки хендлера.
//
// Пока номер попытки меньше retries, сообщение возвращается в retry-топик с
// заголовком flecta-attempt+1. Номер попытки берётся из самого сообщения
// (Message.Attempt и заголовок flecta-attempt, которые уже проверены
// fromRecord: в основной топик заголовок не доверяется), что больше — то и
// верно: так повтор, пришедший из Kafka, не обнуляет счётчик.
//
// Когда попытки исчерпаны, сообщение уходит в DLQ с заголовками
// flecta-error-code, flecta-error (тип ошибки; текст остаётся в логе) и
// flecta-original-topic (исходный топик). Исходный топик сохраняется из
// одноимённого заголовка, чтобы DLQ-сообщение, прочитанное из retry-топика,
// указывало на настоящий источник, а не на <topic>.retry.
//
// Если dlqTopic пуст (подписка на DLQ-топик), возвращается outcome{drop: true}:
// каскад <topic>.dlq.dlq не создаётся, сообщение подтверждается, а провал
// логируется вызывающим как инцидент.
func (p policy) fail(m broker.Message, cause error) outcome {
	attempt := m.Attempt
	if attempt < 0 {
		attempt = 0
	}

	if attempt < p.retries {
		base := m
		base.Attempt = attempt
		retry := broker.RetryMessage(base)
		retry.Topic = p.retryTopic
		if retry.Headers[broker.HeaderTopic] == "" {
			retry = retry.WithHeader(broker.HeaderTopic, originalTopic(m, p.topic))
		}
		return outcome{msg: retry, delay: p.delay}
	}

	if p.dlqTopic == "" {
		return outcome{drop: true}
	}

	dead := m
	dead.Attempt = attempt
	dead.Topic = originalTopic(m, p.topic)
	msg := broker.DLQMessage(dead, cause)
	msg.Topic = p.dlqTopic
	return outcome{msg: msg, dlq: true}
}

// originalTopic возвращает исходный топик сообщения: заголовок
// flecta-original-topic, а при его отсутствии — топик подписки.
func originalTopic(m broker.Message, fallback string) string {
	if t := m.Headers[broker.HeaderTopic]; t != "" {
		return t
	}
	return fallback
}

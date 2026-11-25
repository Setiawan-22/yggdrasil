package resiliency

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
)

// CircuitState represents the state machine of a CircuitBreaker.
type CircuitState uint8

const (
	StateClosed CircuitState = iota
	StateOpen
	StateHalfOpen

	defaultFailureThreshold  = 5
	defaultResetTimeout      = 30 * time.Second
	defaultHalfOpenMaxProbes = 1
)

// ErrCircuitOpen is wrapped in errcontract.ServiceUnavailable when the breaker rejects calls.
var ErrCircuitOpen = errors.New("resiliency: circuit breaker is open")

// CircuitBreakerConfig configures failure thresholds and recovery probing for outbound calls.
type CircuitBreakerConfig struct {
	Name              string
	FailureThreshold  int
	ResetTimeout      time.Duration
	HalfOpenMaxProbes int
	IsFailure         func(error) bool
	Now               func() time.Time
	Logger            *slog.Logger
}

// CircuitBreaker isolates unreliable outbound dependencies (SMTP, Webhooks, KMS)
// to prevent cascading worker stalls.
type CircuitBreaker struct {
	name             string
	failureThreshold int
	resetTimeout     time.Duration
	halfOpenMax      int
	isFailure        func(error) bool
	nowFn            func() time.Time
	logger           *slog.Logger

	mu             sync.Mutex
	state          CircuitState
	failures       int
	halfOpenInUse  int
	halfOpenPassed int
	openedAt       time.Time
}

// NewCircuitBreaker constructs a validated CircuitBreaker.
func NewCircuitBreaker(cfg CircuitBreakerConfig) *CircuitBreaker {
	thresh := cfg.FailureThreshold
	if thresh <= 0 {
		thresh = defaultFailureThreshold
	}
	reset := cfg.ResetTimeout
	if reset <= 0 {
		reset = defaultResetTimeout
	}
	probes := cfg.HalfOpenMaxProbes
	if probes <= 0 {
		probes = defaultHalfOpenMaxProbes
	}
	isFail := cfg.IsFailure
	if isFail == nil {
		isFail = func(err error) bool {
			return err != nil && !errors.Is(err, context.Canceled)
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	name := cfg.Name
	if name == "" {
		name = "outbound"
	}

	return &CircuitBreaker{
		name:             name,
		failureThreshold: thresh,
		resetTimeout:     reset,
		halfOpenMax:      probes,
		isFailure:        isFail,
		nowFn:            nowFn,
		logger:           logger,
		state:            StateClosed,
	}
}

// State returns the current breaker state after applying elapsed open-timeout transitions.
func (cb *CircuitBreaker) State() CircuitState {
	if cb == nil {
		return StateClosed
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.advanceStateLocked(cb.nowFn())
	return cb.state
}

// Execute runs fn if the circuit permits it, transitioning states based on the outcome.
// When open, Execute fails fast with errcontract.ServiceUnavailable("err.resiliency.circuit_open").
func (cb *CircuitBreaker) Execute(ctx context.Context, fn func(context.Context) error) error {
	if cb == nil {
		return fn(ctx)
	}
	if fn == nil {
		return errors.New("resiliency: callback is required")
	}

	now := cb.nowFn()
	cb.mu.Lock()
	cb.advanceStateLocked(now)

	switch cb.state {
	case StateOpen:
		cb.mu.Unlock()
		return errcontract.ServiceUnavailable("err.resiliency.circuit_open").WithParams(map[string]string{
			"dependency": cb.name,
		}).WithCause(ErrCircuitOpen)

	case StateHalfOpen:
		if cb.halfOpenInUse >= cb.halfOpenMax {
			cb.mu.Unlock()
			return errcontract.ServiceUnavailable("err.resiliency.circuit_open").WithParams(map[string]string{
				"dependency": cb.name,
			}).WithCause(ErrCircuitOpen)
		}
		cb.halfOpenInUse++
		cb.mu.Unlock()
		return cb.runAndRecord(ctx, fn, true)

	default:
		cb.mu.Unlock()
		return cb.runAndRecord(ctx, fn, false)
	}
}

func (cb *CircuitBreaker) runAndRecord(ctx context.Context, fn func(context.Context) error, isProbe bool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			cb.recordOutcome(isProbe, errors.New("panic in circuit breaker call"))
			panic(r)
		}
	}()

	err = fn(ctx)
	cb.recordOutcome(isProbe, err)
	return err
}

func (cb *CircuitBreaker) recordOutcome(isProbe bool, callErr error) {
	now := cb.nowFn()
	failed := cb.isFailure(callErr)

	cb.mu.Lock()
	defer cb.mu.Unlock()

	if isProbe && cb.halfOpenInUse > 0 {
		cb.halfOpenInUse--
	}

	if failed {
		cb.failures++
		if isProbe || cb.failures >= cb.failureThreshold {
			prev := cb.state
			cb.state = StateOpen
			cb.openedAt = now
			cb.halfOpenPassed = 0
			if prev != StateOpen {
				cb.logger.Warn("circuit breaker opened",
					"dependency", cb.name,
					"failures", cb.failures,
				)
			}
		}
		return
	}

	switch cb.state {
	case StateHalfOpen:
		cb.halfOpenPassed++
		if cb.halfOpenPassed >= cb.halfOpenMax {
			cb.state = StateClosed
			cb.failures = 0
			cb.halfOpenPassed = 0
			cb.logger.Info("circuit breaker closed after recovery", "dependency", cb.name)
		}
	case StateClosed:
		cb.failures = 0
	}
}

func (cb *CircuitBreaker) advanceStateLocked(now time.Time) {
	if cb.state == StateOpen && !now.Before(cb.openedAt.Add(cb.resetTimeout)) {
		cb.state = StateHalfOpen
		cb.halfOpenInUse = 0
		cb.halfOpenPassed = 0
	}
}

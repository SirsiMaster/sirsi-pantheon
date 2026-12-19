package schedule

import (
	"errors"
	"fmt"
)

// ErrReservationRefused marks a legitimate refusal of a reservation mutation
// (not active, already terminal, not found): the caller's answer, not a server
// fault. Store and database failures never carry it.
var ErrReservationRefused = errors.New("maat: reservation request refused")

// refusal keeps the historical message text verbatim (callers and logs match on
// it) while answering errors.Is(ErrReservationRefused).
type refusal struct{ msg string }

func (r refusal) Error() string      { return r.msg }
func (refusal) Is(target error) bool { return target == ErrReservationRefused }

func refuse(format string, a ...any) error { return refusal{fmt.Sprintf(format, a...)} }

// ErrInvalidReservation marks a malformed Reserve request (bad resource,
// holder, regime or times): the caller's mistake, not a server fault. The
// service answers it 400. routerstore.ErrInvalidInput cannot be used here:
// routerstore imports this package.
var ErrInvalidReservation = errors.New("maat: reservation request invalid")

// invalid keeps the historical message text verbatim, like refusal.
type invalid struct{ msg string }

func (i invalid) Error() string      { return i.msg }
func (invalid) Is(target error) bool { return target == ErrInvalidReservation }

func invalidf(format string, a ...any) error { return invalid{fmt.Sprintf(format, a...)} }

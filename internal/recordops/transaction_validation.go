package recordops

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (s *Service) SetTransactionValidators(validators []TransactionValidator) {
	s.validators = append([]TransactionValidator(nil), validators...)
}

func (s *Service) validateTransaction(ctx context.Context, tx pgx.Tx, request BatchRequest, results []MutationResult) error {
	for _, validator := range s.validators {
		if validator == nil {
			return &Error{Code: CodeInvalidRequest}
		}
		if err := validator.ValidateRecords(ctx, tx, request, results); err != nil {
			return err
		}
	}
	return nil
}

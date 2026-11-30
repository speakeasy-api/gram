package repo

import "context"

type CreateChatMessageParams struct{}

type CreateExternalChatMessageParams struct{}

type UpsertCorrelatedChatMessageParams struct{}

type Queries struct{}

func New(db any) *Queries { return &Queries{} }

func (q *Queries) CreateChatMessage(_ context.Context, _ []CreateChatMessageParams) (int64, error) {
	return 0, nil
}

func (q *Queries) CreateExternalChatMessage(_ context.Context, _ CreateExternalChatMessageParams) (string, error) {
	return "", nil
}

func (q *Queries) UpsertCorrelatedChatMessage(_ context.Context, _ UpsertCorrelatedChatMessageParams) (string, error) {
	return "", nil
}

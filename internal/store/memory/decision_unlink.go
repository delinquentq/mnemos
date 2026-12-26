package memory

import (
	"context"

	"go.klarlabs.de/mnemos/internal/domain"
)

// UnlinkBelief removes the belief from every decision that names it.
func (r DecisionRepository) UnlinkBelief(_ context.Context, claimID string, by domain.WrittenBy) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	return r.unlinkLocked(func(belief string) bool { return belief == claimID }, by)
}

func (r DecisionRepository) unlinkLocked(gone func(belief string) bool, by domain.WrittenBy) error {
	for _, id := range r.state.decisionOrder {
		current := r.currentLocked(id)
		if current == nil {
			continue
		}
		after := current.WithoutBeliefs(gone)
		if err := r.changeLocked(current, after, domain.DecisionRevised, by); err != nil {
			return err
		}
		for _, belief := range domain.BeliefsDropped(current, after) {
			delete(r.state.decisionBeliefs[id], belief)
		}
	}
	return nil
}

// ResetMemory implements [ports.MemoryResetter]. Nothing here can fail half way.
func (r DecisionRepository) ResetMemory(ctx context.Context, keepEvents bool, by domain.WrittenBy) error {
	r.state.mu.Lock()
	if err := r.unlinkLocked(func(string) bool { return true }, by); err != nil {
		r.state.mu.Unlock()
		return err
	}
	r.state.claimEntities = map[claimEntityKey]string{}
	r.state.mu.Unlock()
	if err := RelationshipRepository(r).DeleteAll(ctx); err != nil {
		return err
	}
	if err := EmbeddingRepository(r).DeleteAll(ctx); err != nil {
		return err
	}
	if err := ClaimRepository(r).DeleteAll(ctx); err != nil || keepEvents {
		return err
	}
	return EventRepository(r).DeleteAll(ctx)
}

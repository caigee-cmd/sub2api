package service

import "context"

// A dot cannot occur in user-selected keys. Only these server-issued keys
// require a live membership check; personal keys retain their cache fast path.
const subsiteKeyPrefix = "sk-site."

func (s *APIKeyService) CreateSubsiteKey(ctx context.Context, userID, membershipID, groupID int64) (*APIKey, error) {
	if membershipID <= 0 || groupID <= 0 {
		return nil, ErrSubsiteInvalid
	}
	if s.subsiteRepo == nil {
		return nil, ErrSubsiteAccess
	}
	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	group, err := s.groupRepo.GetByID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if group.IsSubscriptionType() || !s.canUserBindGroup(ctx, user, group) {
		return nil, ErrSubsiteAccess
	}
	if err := s.checkAPIKeyCreateLimits(ctx, userID); err != nil {
		return nil, err
	}
	key, err := generatePrefixedKey(subsiteKeyPrefix)
	if err != nil {
		return nil, err
	}
	id, name, err := s.subsiteRepo.CreateCustomerKey(ctx, userID, membershipID, groupID, key)
	if err != nil {
		return nil, err
	}
	s.InvalidateAuthCacheByKey(ctx, key)
	return &APIKey{ID: id, Name: name, Key: key, UserID: userID, GroupID: &groupID, Status: StatusActive}, nil
}

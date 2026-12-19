package jellyfin

import "github.com/andreisugu/tektifin/internal/store"

// sessionDtoWithState adds persisted client capabilities and NowViewing state to
// the base session DTO. The owner is used for item ACLs, including admin views of
// another user's session.
func (h *Handler) sessionDtoWithState(sess *store.Session, owner *store.User) SessionInfoDto {
	dto := toSessionDto(sess, owner, h.serverID)
	if h.store == nil {
		return dto
	}
	if caps, err := h.store.GetSessionCapabilities(sess.Token); err == nil && caps != nil {
		dto.Capabilities = toClientCapabilitiesDto(caps)
		dto.PlayableMediaTypes = nonNilStringSlice(caps.PlayableMediaTypes)
		dto.SupportedCommands = nonNilStringSlice(caps.SupportedCommands)
		dto.SupportsMediaControl = caps.SupportsMediaControl
		// SupportsRemoteControl remains false until remote control is implemented.
	}
	itemID, err := h.store.GetSessionViewing(sess.Token)
	if err != nil || itemID == "" {
		return dto
	}
	it, err := h.store.GetItem(itemID, owner.ID, false)
	if err != nil || !h.canAccessItem(owner, it) {
		return dto
	}
	item := toBaseItemDtoForUser(it, h.serverID, false, owner, nil)
	dto.NowViewingItem = &item
	return dto
}

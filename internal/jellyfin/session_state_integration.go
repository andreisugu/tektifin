package jellyfin

import (
	"net/http"

	"github.com/andreisugu/tektifin/internal/store"
)

// sessionDtoForRequest adds the authenticated HTTP peer to the session projection.
// Other users' endpoints are not stored and are deliberately left unset.
func (h *Handler) sessionDtoForRequest(sess *store.Session, owner *store.User, r *http.Request) SessionInfoDto {
	dto := h.sessionDtoWithState(sess, owner)
	dto.RemoteEndPoint = h.clientIP(r)
	return dto
}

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
	if customName, err := h.store.GetDeviceCustomName(sess.DeviceID); err == nil && customName != "" {
		dto.DeviceName = customName
		dto.HasCustomDeviceName = true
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

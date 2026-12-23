package jellyfin

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

const ServerVersion = "10.10.7"

// PublicSystemInfo matches Jellyfin 10.10 /System/Info/Public.
type PublicSystemInfo struct {
	LocalAddress           string `json:"LocalAddress"`
	ServerName             string `json:"ServerName"`
	Version                string `json:"Version"`
	ProductName            string `json:"ProductName"`
	OperatingSystem        string `json:"OperatingSystem"`
	Id                     string `json:"Id"`
	StartupWizardCompleted bool   `json:"StartupWizardCompleted"`
}

// SystemInfo matches Jellyfin 10.10 /System/Info.
type SystemInfo struct {
	PublicSystemInfo
	OperatingSystemDisplayName string `json:"OperatingSystemDisplayName"`
	HasPendingRestart          bool   `json:"HasPendingRestart"`
	IsShuttingDown             bool   `json:"IsShuttingDown"`
	SupportsLibraryMonitor     bool   `json:"SupportsLibraryMonitor"`
	WebSocketPortNumber        int    `json:"WebSocketPortNumber"`
	CanSelfRestart             bool   `json:"CanSelfRestart"`
	CanLaunchWebBrowser        bool   `json:"CanLaunchWebBrowser"`
	HasUpdateAvailable         bool   `json:"HasUpdateAvailable"`
	EncoderLocation            string `json:"EncoderLocation"`
	SystemArchitecture         string `json:"SystemArchitecture"`
	CompletedInstallations     []any  `json:"CompletedInstallations"`
	CastReceiverApplications   []any  `json:"CastReceiverApplications"`
	TranscodingTempPath        string `json:"TranscodingTempPath"`
	ProgramDataPath            string `json:"ProgramDataPath"`
	WebPath                    string `json:"WebPath"`
	ItemsByNamePath            string `json:"ItemsByNamePath"`
	CachePath                  string `json:"CachePath"`
	LogPath                    string `json:"LogPath"`
	InternalMetadataPath       string `json:"InternalMetadataPath"`
	ServerType                 string `json:"ServerType"`
}

// UserDto matches Jellyfin 10.10 UserDto.
type UserDto struct {
	Name                    string            `json:"Name"`
	ServerId                string            `json:"ServerId"`
	Id                      string            `json:"Id"`
	PrimaryImageTag         string            `json:"PrimaryImageTag,omitempty"`
	PrimaryImageAspectRatio *float64          `json:"PrimaryImageAspectRatio,omitempty"`
	ServerName              string            `json:"ServerName,omitempty"`
	HasPassword             bool              `json:"HasPassword"`
	HasConfiguredPassword   bool              `json:"HasConfiguredPassword"`
	HasConfiguredEasyPass   bool              `json:"HasConfiguredEasyPassword"`
	EnableAutoLogin         bool              `json:"EnableAutoLogin"`
	LastLoginDate           *string           `json:"LastLoginDate,omitempty"`
	LastActivityDate        *string           `json:"LastActivityDate,omitempty"`
	Configuration           UserConfiguration `json:"Configuration"`
	Policy                  UserPolicy        `json:"Policy"`
}

type UserConfiguration struct {
	AudioLanguagePreference    string   `json:"AudioLanguagePreference,omitempty"`
	PlayDefaultAudioTrack      bool     `json:"PlayDefaultAudioTrack"`
	SubtitleLanguagePreference string   `json:"SubtitleLanguagePreference"`
	DisplayMissingEpisodes     bool     `json:"DisplayMissingEpisodes"`
	GroupedFolders             []string `json:"GroupedFolders"`
	SubtitleMode               string   `json:"SubtitleMode"`
	DisplayCollectionsView     bool     `json:"DisplayCollectionsView"`
	EnableLocalPassword        bool     `json:"EnableLocalPassword"`
	OrderedViews               []string `json:"OrderedViews"`
	LatestItemsExcludes        []string `json:"LatestItemsExcludes"`
	MyMediaExcludes            []string `json:"MyMediaExcludes"`
	HidePlayedInLatest         bool     `json:"HidePlayedInLatest"`
	RememberAudioSelections    bool     `json:"RememberAudioSelections"`
	RememberSubtitleSelections bool     `json:"RememberSubtitleSelections"`
	EnableNextEpisodeAutoPlay  bool     `json:"EnableNextEpisodeAutoPlay"`
	CastReceiverId             string   `json:"CastReceiverId"`
}

type AccessSchedule struct {
	Id        int     `json:"Id"`
	UserId    string  `json:"UserId"`
	DayOfWeek string  `json:"DayOfWeek"`
	StartHour float64 `json:"StartHour"`
	EndHour   float64 `json:"EndHour"`
}

type UserPolicy struct {
	IsAdministrator                  bool             `json:"IsAdministrator"`
	IsHidden                         bool             `json:"IsHidden"`
	EnableCollectionManagement       bool             `json:"EnableCollectionManagement"`
	EnableSubtitleManagement         bool             `json:"EnableSubtitleManagement"`
	EnableLyricManagement            bool             `json:"EnableLyricManagement"`
	IsDisabled                       bool             `json:"IsDisabled"`
	MaxParentalRating                *int             `json:"MaxParentalRating,omitempty"`
	BlockedTags                      []string         `json:"BlockedTags"`
	AllowedTags                      []string         `json:"AllowedTags"`
	EnableUserPreferenceAccess       bool             `json:"EnableUserPreferenceAccess"`
	AccessSchedules                  []AccessSchedule `json:"AccessSchedules"`
	BlockUnratedItems                []string         `json:"BlockUnratedItems"`
	EnableRemoteControlOfOtherUsers  bool             `json:"EnableRemoteControlOfOtherUsers"`
	EnableSharedDeviceControl        bool             `json:"EnableSharedDeviceControl"`
	EnableRemoteAccess               bool             `json:"EnableRemoteAccess"`
	EnableLiveTvManagement           bool             `json:"EnableLiveTvManagement"`
	EnableLiveTvAccess               bool             `json:"EnableLiveTvAccess"`
	EnableMediaPlayback              bool             `json:"EnableMediaPlayback"`
	EnableAudioPlaybackTranscoding   bool             `json:"EnableAudioPlaybackTranscoding"`
	EnableVideoPlaybackTranscoding   bool             `json:"EnableVideoPlaybackTranscoding"`
	EnablePlaybackRemuxing           bool             `json:"EnablePlaybackRemuxing"`
	ForceRemoteSourceTranscoding     bool             `json:"ForceRemoteSourceTranscoding"`
	EnableContentDeletion            bool             `json:"EnableContentDeletion"`
	EnableContentDeletionFromFolders []string         `json:"EnableContentDeletionFromFolders"`
	EnableContentDownloading         bool             `json:"EnableContentDownloading"`
	EnableSyncTranscoding            bool             `json:"EnableSyncTranscoding"`
	EnableMediaConversion            bool             `json:"EnableMediaConversion"`
	EnabledDevices                   []string         `json:"EnabledDevices"`
	EnableAllDevices                 bool             `json:"EnableAllDevices"`
	EnabledChannels                  []string         `json:"EnabledChannels"`
	EnableAllChannels                bool             `json:"EnableAllChannels"`
	EnabledFolders                   []string         `json:"EnabledFolders"`
	EnableAllFolders                 bool             `json:"EnableAllFolders"`
	InvalidLoginAttemptCount         int              `json:"InvalidLoginAttemptCount"`
	LoginAttemptsBeforeLockout       int              `json:"LoginAttemptsBeforeLockout"`
	MaxActiveSessions                int              `json:"MaxActiveSessions"`
	EnablePublicSharing              bool             `json:"EnablePublicSharing"`
	BlockedMediaFolders              []string         `json:"BlockedMediaFolders"`
	BlockedChannels                  []string         `json:"BlockedChannels"`
	RemoteClientBitrateLimit         int              `json:"RemoteClientBitrateLimit"`
	AuthenticationProviderId         string           `json:"AuthenticationProviderId"`
	PasswordResetProviderId          string           `json:"PasswordResetProviderId"`
	SyncPlayAccess                   string           `json:"SyncPlayAccess"`
}

type ForgotPasswordResult struct {
	Action            string  `json:"Action"`
	PinFile           string  `json:"PinFile"`
	PinExpirationDate *string `json:"PinExpirationDate,omitempty"`
}

type PinRedeemResult struct {
	Success    bool     `json:"Success"`
	UsersReset []string `json:"UsersReset"`
}

// SessionUserInfo identifies an additional user attached to a session.
type SessionUserInfo struct {
	UserId   string `json:"UserId"`
	UserName string `json:"UserName,omitempty"`
}

// QueueItem identifies one item in a session's now-playing queue.
type QueueItem struct {
	Id             string `json:"Id"`
	PlaylistItemId string `json:"PlaylistItemId,omitempty"`
}

// TranscodingInfo describes transcoding state when a server actually provides it.
// Tektifin currently leaves this pointer nil because it does not transcode.
type TranscodingInfo struct {
	AudioChannels            *int     `json:"AudioChannels,omitempty"`
	AudioCodec               string   `json:"AudioCodec,omitempty"`
	Bitrate                  *int     `json:"Bitrate,omitempty"`
	CompletionPercentage     *float64 `json:"CompletionPercentage,omitempty"`
	Container                string   `json:"Container,omitempty"`
	Framerate                *float64 `json:"Framerate,omitempty"`
	HardwareAccelerationType string   `json:"HardwareAccelerationType,omitempty"`
	Height                   *int     `json:"Height,omitempty"`
	IsAudioDirect            bool     `json:"IsAudioDirect"`
	IsVideoDirect            bool     `json:"IsVideoDirect"`
	TranscodeReasons         []string `json:"TranscodeReasons"`
	VideoCodec               string   `json:"VideoCodec,omitempty"`
	Width                    *int     `json:"Width,omitempty"`
}

// SessionInfoDto matches Jellyfin 10.10 SessionInfoDto.
type SessionInfoDto struct {
	Id                       string                 `json:"Id"`
	UserId                   string                 `json:"UserId"`
	UserName                 string                 `json:"UserName"`
	AdditionalUsers          []SessionUserInfo      `json:"AdditionalUsers"`
	Client                   string                 `json:"Client"`
	LastActivityDate         string                 `json:"LastActivityDate"`
	LastPausedDate           *string                `json:"LastPausedDate,omitempty"`
	LastPlaybackCheckIn      string                 `json:"LastPlaybackCheckIn"`
	DeviceName               string                 `json:"DeviceName"`
	DeviceType               string                 `json:"DeviceType,omitempty"`
	DeviceId                 string                 `json:"DeviceId"`
	HasCustomDeviceName      bool                   `json:"HasCustomDeviceName"`
	ApplicationVersion       string                 `json:"ApplicationVersion"`
	IsActive                 bool                   `json:"IsActive"`
	SupportsMediaControl     bool                   `json:"SupportsMediaControl"`
	SupportsRemoteControl    bool                   `json:"SupportsRemoteControl"`
	PlayableMediaTypes       []string               `json:"PlayableMediaTypes"`
	SupportedCommands        []string               `json:"SupportedCommands"`
	Capabilities             *ClientCapabilitiesDto `json:"Capabilities,omitempty"`
	ServerId                 string                 `json:"ServerId"`
	NowPlayingItem           *BaseItemDto           `json:"NowPlayingItem,omitempty"`
	NowPlayingQueue          []QueueItem            `json:"NowPlayingQueue"`
	NowPlayingQueueFullItems []BaseItemDto          `json:"NowPlayingQueueFullItems"`
	NowViewingItem           *BaseItemDto           `json:"NowViewingItem,omitempty"`
	PlayState                *PlayerStateInfo       `json:"PlayState,omitempty"`
	PlaylistItemId           string                 `json:"PlaylistItemId,omitempty"`
	RemoteEndPoint           string                 `json:"RemoteEndPoint,omitempty"`
	TranscodingInfo          *TranscodingInfo       `json:"TranscodingInfo,omitempty"`
	UserPrimaryImageTag      string                 `json:"UserPrimaryImageTag,omitempty"`
}

// PlayerStateInfo matches Jellyfin 10.10 PlayerStateInfo for /Sessions.
type PlayerStateInfo struct {
	PositionTicks       *int64 `json:"PositionTicks,omitempty"`
	CanSeek             bool   `json:"CanSeek"`
	IsPaused            bool   `json:"IsPaused"`
	IsMuted             bool   `json:"IsMuted"`
	LiveStreamId        string `json:"LiveStreamId,omitempty"`
	PlayMethod          string `json:"PlayMethod,omitempty"`
	PlaybackOrder       string `json:"PlaybackOrder"`
	RepeatMode          string `json:"RepeatMode"`
	VolumeLevel         *int   `json:"VolumeLevel,omitempty"`
	MediaSourceId       string `json:"MediaSourceId,omitempty"`
	AudioStreamIndex    *int   `json:"AudioStreamIndex,omitempty"`
	SubtitleStreamIndex *int   `json:"SubtitleStreamIndex,omitempty"`
}

// AuthenticationResult matches POST /Users/AuthenticateByName response.
type AuthenticationResult struct {
	User        UserDto        `json:"User"`
	SessionInfo SessionInfoDto `json:"SessionInfo"`
	AccessToken string         `json:"AccessToken"`
	ServerId    string         `json:"ServerId"`
}

// QueryResult wraps paginated item lists.
type QueryResult struct {
	Items            []BaseItemDto `json:"Items"`
	TotalRecordCount int           `json:"TotalRecordCount"`
	StartIndex       int           `json:"StartIndex"`
}

// UserItemDataDto matches Jellyfin 10.10 UserItemDataDto.
type UserItemDataDto struct {
	PlaybackPositionTicks int64    `json:"PlaybackPositionTicks"`
	PlayCount             int      `json:"PlayCount"`
	IsFavorite            bool     `json:"IsFavorite"`
	Likes                 *bool    `json:"Likes,omitempty"`
	Rating                *float64 `json:"Rating,omitempty"`
	Played                bool     `json:"Played"`
	Key                   string   `json:"Key"`
	ItemId                string   `json:"ItemId"`
	UnplayedItemCount     *int     `json:"UnplayedItemCount,omitempty"`
	PlayedPercentage      float64  `json:"PlayedPercentage,omitempty"`
	LastPlayedDate        *string  `json:"LastPlayedDate,omitempty"`
}

// BaseItemDto matches Jellyfin 10.10 BaseItemDto for Libraries, Series, Seasons, Episodes, Movies, Genres.
type BaseItemDto struct {
	Name                    string                              `json:"Name"`
	OriginalTitle           string                              `json:"OriginalTitle,omitempty"`
	ServerId                string                              `json:"ServerId"`
	Id                      string                              `json:"Id"`
	Etag                    string                              `json:"Etag,omitempty"`
	DateCreated             string                              `json:"DateCreated,omitempty"`
	Container               string                              `json:"Container,omitempty"`
	SortName                string                              `json:"SortName,omitempty"`
	PremiereDate            string                              `json:"PremiereDate,omitempty"`
	Path                    string                              `json:"Path,omitempty"`
	Overview                string                              `json:"Overview,omitempty"`
	Taglines                []string                            `json:"Taglines,omitempty"`
	Genres                  []string                            `json:"Genres"`
	Tags                    []string                            `json:"Tags,omitempty"`
	GenreItems              []NameGuidPair                      `json:"GenreItems,omitempty"`
	Studios                 []NameGuidPair                      `json:"Studios,omitempty"`
	CommunityRating         *float64                            `json:"CommunityRating,omitempty"`
	OfficialRating          string                              `json:"OfficialRating,omitempty"`
	ProductionYear          *int                                `json:"ProductionYear,omitempty"`
	RunTimeTicks            *int64                              `json:"RunTimeTicks,omitempty"`
	IndexNumber             *int                                `json:"IndexNumber,omitempty"`
	IndexNumberEnd          *int                                `json:"IndexNumberEnd,omitempty"`
	ParentIndexNumber       *int                                `json:"ParentIndexNumber,omitempty"`
	ProviderIds             map[string]string                   `json:"ProviderIds"`
	IsFolder                bool                                `json:"IsFolder"`
	ParentId                string                              `json:"ParentId,omitempty"`
	Type                    string                              `json:"Type"`
	CollectionType          string                              `json:"CollectionType,omitempty"`
	MediaType               string                              `json:"MediaType,omitempty"`
	ExtraType               string                              `json:"ExtraType,omitempty"`
	Status                  string                              `json:"Status,omitempty"`
	SeriesName              string                              `json:"SeriesName,omitempty"`
	SeriesId                string                              `json:"SeriesId,omitempty"`
	SeasonId                string                              `json:"SeasonId,omitempty"`
	SeasonName              string                              `json:"SeasonName,omitempty"`
	SeriesPrimaryImageTag   string                              `json:"SeriesPrimaryImageTag,omitempty"`
	ParentBackdropItemId    string                              `json:"ParentBackdropItemId,omitempty"`
	ParentBackdropImageTags []string                            `json:"ParentBackdropImageTags,omitempty"`
	ImageTags               map[string]string                   `json:"ImageTags"`
	BackdropImageTags       []string                            `json:"BackdropImageTags"`
	ImageBlurHashes         map[string]map[string]string        `json:"ImageBlurHashes,omitempty"`
	ChildCount              *int                                `json:"ChildCount,omitempty"`
	RecursiveItemCount      *int                                `json:"RecursiveItemCount,omitempty"`
	LocationType            string                              `json:"LocationType"`
	LockData                bool                                `json:"LockData,omitempty"`
	VideoType               string                              `json:"VideoType,omitempty"`
	CanDelete               bool                                `json:"CanDelete"`
	CanDownload             bool                                `json:"CanDownload"`
	HasSubtitles            bool                                `json:"HasSubtitles,omitempty"`
	MediaSources            []MediaSourceInfo                   `json:"MediaSources,omitempty"`
	MediaStreams            []MediaStreamDto                    `json:"MediaStreams,omitempty"`
	Trickplay               map[string]map[string]TrickplayInfo `json:"Trickplay,omitempty"`
	Chapters                []ChapterDto                        `json:"Chapters,omitempty"`
	People                  []PersonDto                         `json:"People,omitempty"`
	UserData                UserItemDataDto                     `json:"UserData"`
	// PlaylistItemId identifies one entry inside a playlist response, which is what
	// stock Jellyfin clients send back to DELETE or Move a single row.
	PlaylistItemId string `json:"PlaylistItemId,omitempty"`
}

// chapterImageDateModifiedSentinel is the .NET DateTime.MinValue wire format that
// official 10.10.7 ALWAYS emits for ChapterInfo.ImageDateModified when no chapter
// image exists (digest-pinned P8 capture: "0001-01-01T00:00:00.0000000Z", a
// non-nullable always-emitted string). Tektifin never extracts chapter images, so
// the sentinel is constant; ImageTag/ImagePath stay omitted entirely.
const chapterImageDateModifiedSentinel = "0001-01-01T00:00:00.0000000Z"

type ChapterDto struct {
	StartPositionTicks int64  `json:"StartPositionTicks"`
	Name               string `json:"Name"`
	ImageDateModified  string `json:"ImageDateModified"`
}

// TrickplayInfo describes one pre-generated trickplay tile set (Jellyfin 10.10
// TrickplayInfoDto). Tektifin never generates tiles: it only advertises and serves
// the .trickplay folders that were written next to the media file beforehand.
type TrickplayInfo struct {
	Width          int `json:"Width"`
	Height         int `json:"Height"`
	TileWidth      int `json:"TileWidth"`
	TileHeight     int `json:"TileHeight"`
	ThumbnailCount int `json:"ThumbnailCount"`
	Interval       int `json:"Interval"`
	Bandwidth      int `json:"Bandwidth"`
}

type PersonDto struct {
	Name            string `json:"Name"`
	Id              string `json:"Id"`
	Role            string `json:"Role,omitempty"`
	Type            string `json:"Type"`
	PrimaryImageTag string `json:"PrimaryImageTag,omitempty"`
}

type MediaSegmentDto struct {
	Id         string `json:"Id"`
	ItemId     string `json:"ItemId"`
	Type       string `json:"Type"`
	StartTicks int64  `json:"StartTicks"`
	EndTicks   int64  `json:"EndTicks"`
}

type RemoteSubtitleInfo struct {
	ThreeLetterISOLanguageName string `json:"ThreeLetterISOLanguageName"`
	Id                         string `json:"Id"`
	ProviderName               string `json:"ProviderName"`
	Name                       string `json:"Name"`
	Format                     string `json:"Format"`
	IsHashMatch                bool   `json:"IsHashMatch"`
}

type NameGuidPair struct {
	Name string `json:"Name"`
	Id   string `json:"Id"`
}

// MediaSourceInfo matches Jellyfin 10.10 MediaSourceInfo (DirectPlay-only).
type MediaSourceInfo struct {
	Protocol                   string           `json:"Protocol"`
	Id                         string           `json:"Id"`
	Path                       string           `json:"Path"`
	Type                       string           `json:"Type"`
	Container                  string           `json:"Container"`
	Size                       int64            `json:"Size"`
	Name                       string           `json:"Name"`
	IsRemote                   bool             `json:"IsRemote"`
	ETag                       string           `json:"ETag,omitempty"`
	RunTimeTicks               *int64           `json:"RunTimeTicks,omitempty"`
	ReadAtNativeFramerate      bool             `json:"ReadAtNativeFramerate"`
	IgnoreDts                  bool             `json:"IgnoreDts"`
	IgnoreIndex                bool             `json:"IgnoreIndex"`
	GenPtsInput                bool             `json:"GenPtsInput"`
	SupportsTranscoding        bool             `json:"SupportsTranscoding"`
	SupportsDirectStream       bool             `json:"SupportsDirectStream"`
	SupportsDirectPlay         bool             `json:"SupportsDirectPlay"`
	IsInfiniteStream           bool             `json:"IsInfiniteStream"`
	RequiresOpening            bool             `json:"RequiresOpening"`
	RequiresClosing            bool             `json:"RequiresClosing"`
	RequiresLooping            bool             `json:"RequiresLooping"`
	SupportsProbing            bool             `json:"SupportsProbing"`
	VideoType                  string           `json:"VideoType"`
	MediaStreams               []MediaStreamDto `json:"MediaStreams"`
	MediaAttachments           []any            `json:"MediaAttachments"`
	Formats                    []string         `json:"Formats"`
	Bitrate                    int64            `json:"Bitrate,omitempty"`
	DefaultAudioStreamIndex    *int             `json:"DefaultAudioStreamIndex,omitempty"`
	DefaultSubtitleStreamIndex *int             `json:"DefaultSubtitleStreamIndex,omitempty"`
	DirectStreamUrl            string           `json:"DirectStreamUrl,omitempty"`

	// HasSegments, UseMostCompatibleTranscodingProfile and RequiredHttpHeaders are
	// always present on official 10.10.7 direct-play File sources (checked-in
	// golden p17_client_flow PlaybackInfo captures emit them on every capture).
	// stampDirectPlaySourceFieldsP17 sets values that are true for Tektifin:
	// it never serves HLS segments, never transcodes and needs no source headers.
	HasSegments                         bool              `json:"HasSegments"`
	UseMostCompatibleTranscodingProfile bool              `json:"UseMostCompatibleTranscodingProfile"`
	RequiredHttpHeaders                 map[string]string `json:"RequiredHttpHeaders"`
}

// MediaStreamDto matches Jellyfin 10.10 MediaStream.
type MediaStreamDto struct {
	Codec                    string   `json:"Codec,omitempty"`
	Language                 string   `json:"Language,omitempty"`
	Title                    string   `json:"Title,omitempty"`
	DisplayTitle             string   `json:"DisplayTitle,omitempty"`
	IsInterlaced             bool     `json:"IsInterlaced"`
	IsDefault                bool     `json:"IsDefault"`
	IsForced                 bool     `json:"IsForced"`
	Height                   *int     `json:"Height,omitempty"`
	Width                    *int     `json:"Width,omitempty"`
	BitDepth                 *int     `json:"BitDepth,omitempty"`
	AverageFrameRate         *float64 `json:"AverageFrameRate,omitempty"`
	RealFrameRate            *float64 `json:"RealFrameRate,omitempty"`
	VideoRange               string   `json:"VideoRange,omitempty"`
	VideoRangeType           string   `json:"VideoRangeType,omitempty"`
	Channels                 *int     `json:"Channels,omitempty"`
	ChannelLayout            string   `json:"ChannelLayout,omitempty"`
	SampleRate               *int     `json:"SampleRate,omitempty"`
	Type                     string   `json:"Type"`
	Index                    int      `json:"Index"`
	IsExternal               bool     `json:"IsExternal"`
	DeliveryMethod           string   `json:"DeliveryMethod,omitempty"`
	DeliveryUrl              string   `json:"DeliveryUrl,omitempty"`
	IsExternalUrl            bool     `json:"IsExternalUrl"`
	IsTextSubtitleStream     bool     `json:"IsTextSubtitleStream"`
	SupportsExternalStream   bool     `json:"SupportsExternalStream"`
	IsAVC                    bool     `json:"IsAVC"`
	AudioSpatialFormat       string   `json:"AudioSpatialFormat,omitempty"`
	IsHearingImpaired        *bool    `json:"IsHearingImpaired,omitempty"`
	LocalizedDefault         string   `json:"LocalizedDefault,omitempty"`
	LocalizedExternal        string   `json:"LocalizedExternal,omitempty"`
	LocalizedForced          string   `json:"LocalizedForced,omitempty"`
	LocalizedHearingImpaired string   `json:"LocalizedHearingImpaired,omitempty"`
	LocalizedUndefined       string   `json:"LocalizedUndefined,omitempty"`
	Path                     string   `json:"Path,omitempty"`
}

// PlaybackInfoResponse matches POST/GET /Items/{id}/PlaybackInfo.
type PlaybackInfoResponse struct {
	MediaSources  []MediaSourceInfo `json:"MediaSources"`
	PlaySessionId string            `json:"PlaySessionId"`
	ErrorCode     string            `json:"ErrorCode,omitempty"`
}

// SearchHintResult matches GET /Search/Hints.
type SearchHintResult struct {
	SearchHints      []SearchHint `json:"SearchHints"`
	TotalRecordCount int          `json:"TotalRecordCount"`
}

type SearchHint struct {
	ItemId                string  `json:"ItemId"`
	Id                    string  `json:"Id"`
	Name                  string  `json:"Name"`
	ProductionYear        *int    `json:"ProductionYear,omitempty"`
	PrimaryImageTag       string  `json:"PrimaryImageTag,omitempty"`
	Type                  string  `json:"Type"`
	RunTimeTicks          *int64  `json:"RunTimeTicks,omitempty"`
	MediaType             string  `json:"MediaType,omitempty"`
	Series                string  `json:"Series,omitempty"`
	SeriesId              string  `json:"SeriesId,omitempty"`
	IndexNumber           *int    `json:"IndexNumber,omitempty"`
	ParentIndexNumber     *int    `json:"ParentIndexNumber,omitempty"`
	PrimaryImageAspectRat float64 `json:"PrimaryImageAspectRatio,omitempty"`
}

// --- Converters ---

// toUserDto renders UserDto; hasCollections mirrors Jellyfin, which only shows
// the Collections view in a user's settings when at least one BoxSet exists.
func toUserDto(u *store.User, serverID string, hasCollections bool) UserDto {
	subLang := u.SubtitleLang
	subMode := u.SubtitleMode
	if subMode == "" {
		subMode = "Default"
	}
	orderedViews := nonNilStringSlice(u.OrderedViews)
	excludes := nonNilStringSlice(u.MyMediaExcludes)
	enFolders := nonNilStringSlice(u.EnabledLibraries)
	// Folder-access tri-state: an explicit EnableAllFolders recording is emitted
	// as-is so deny-all (false with an empty EnabledFolders) round-trips truthfully;
	// a legacy user (never recorded) keeps the historical derivation where an empty
	// list reads as "all folders".
	enableAllFolders := len(enFolders) == 0
	if u.Policy.EnableAllFolders != nil {
		enableAllFolders = *u.Policy.EnableAllFolders
	}
	cfg := u.Config
	grouped := nonNilStringSlice(cfg.GroupedFolders)
	latestExcludes := nonNilStringSlice(cfg.LatestItemsExcludes)
	castReceiver := cfg.CastReceiverId
	if castReceiver == "" {
		castReceiver = "F007D354"
	}
	pol := u.Policy
	outSchedules := make([]AccessSchedule, 0, len(u.AccessSchedules))
	for i, schedule := range u.AccessSchedules {
		outSchedules = append(outSchedules, AccessSchedule{
			Id:        i + 1,
			UserId:    u.ID,
			DayOfWeek: schedule.DayOfWeek,
			StartHour: schedule.StartHour,
			EndHour:   schedule.EndHour,
		})
	}
	hasPassword := u.PasswordHash != ""
	dto := UserDto{
		Name:                  u.Username,
		ServerId:              serverID,
		Id:                    u.ID,
		PrimaryImageTag:       u.AvatarTag,
		HasPassword:           hasPassword,
		HasConfiguredPassword: hasPassword,
		HasConfiguredEasyPass: false,
		EnableAutoLogin:       false,
		Configuration: UserConfiguration{
			AudioLanguagePreference:    u.AudioLang,
			PlayDefaultAudioTrack:      cfg.PlayDefaultAudioTrack,
			SubtitleLanguagePreference: subLang,
			DisplayMissingEpisodes:     cfg.DisplayMissingEpisodes,
			GroupedFolders:             grouped,
			SubtitleMode:               subMode,
			DisplayCollectionsView:     cfg.DisplayCollectionsView || hasCollections,
			EnableLocalPassword:        cfg.EnableLocalPassword,
			OrderedViews:               orderedViews,
			LatestItemsExcludes:        latestExcludes,
			MyMediaExcludes:            excludes,
			HidePlayedInLatest:         u.HidePlayedInLatest,
			RememberAudioSelections:    cfg.RememberAudioSelections,
			RememberSubtitleSelections: cfg.RememberSubtitleSelections,
			EnableNextEpisodeAutoPlay:  cfg.EnableNextEpisodeAutoPlay,
			CastReceiverId:             castReceiver,
		},
		Policy: UserPolicy{
			IsAdministrator:                  u.IsAdmin,
			IsHidden:                         u.IsHidden,
			EnableCollectionManagement:       pol.EnableCollectionManagement,
			EnableSubtitleManagement:         pol.EnableSubtitleManagement,
			EnableLyricManagement:            pol.EnableLyricManagement,
			IsDisabled:                       u.IsDisabled,
			BlockedTags:                      nonNilStringSlice(pol.BlockedTags),
			AllowedTags:                      nonNilStringSlice(pol.AllowedTags),
			EnableUserPreferenceAccess:       pol.EnableUserPreferenceAccess,
			AccessSchedules:                  outSchedules,
			BlockUnratedItems:                nonNilStringSlice(pol.BlockUnratedItems),
			EnableRemoteControlOfOtherUsers:  pol.EnableRemoteControlOfOtherUsers,
			EnableSharedDeviceControl:        pol.EnableSharedDeviceControl,
			EnableRemoteAccess:               u.EnableRemoteAccess,
			EnableLiveTvManagement:           pol.EnableLiveTvManagement,
			EnableLiveTvAccess:               pol.EnableLiveTvAccess,
			EnableMediaPlayback:              pol.EnableMediaPlayback,
			EnableAudioPlaybackTranscoding:   pol.EnableAudioPlaybackTranscoding,
			EnableVideoPlaybackTranscoding:   pol.EnableVideoPlaybackTranscoding,
			EnablePlaybackRemuxing:           pol.EnablePlaybackRemuxing,
			ForceRemoteSourceTranscoding:     pol.ForceRemoteSourceTranscoding,
			EnableContentDeletion:            pol.EnableContentDeletion,
			EnableContentDeletionFromFolders: nonNilStringSlice(pol.EnableContentDeletionFromFolders),
			EnableContentDownloading:         pol.EnableContentDownloading,
			EnableSyncTranscoding:            pol.EnableSyncTranscoding,
			EnableMediaConversion:            pol.EnableMediaConversion,
			EnabledDevices:                   nonNilStringSlice(pol.EnabledDevices),
			EnableAllDevices:                 pol.EnableAllDevices,
			EnabledChannels:                  nonNilStringSlice(pol.EnabledChannels),
			EnableAllChannels:                pol.EnableAllChannels,
			EnabledFolders:                   enFolders,
			EnableAllFolders:                 enableAllFolders,
			InvalidLoginAttemptCount:         pol.InvalidLoginAttemptCount,
			LoginAttemptsBeforeLockout:       pol.LoginAttemptsBeforeLockout,
			MaxActiveSessions:                pol.MaxActiveSessions,
			EnablePublicSharing:              pol.EnablePublicSharing,
			BlockedMediaFolders:              nonNilStringSlice(pol.BlockedMediaFolders),
			BlockedChannels:                  nonNilStringSlice(pol.BlockedChannels),
			RemoteClientBitrateLimit:         pol.RemoteClientBitrateLimit,
			AuthenticationProviderId:         pol.AuthenticationProviderId,
			PasswordResetProviderId:          pol.PasswordResetProviderId,
			SyncPlayAccess:                   pol.SyncPlayAccess,
		},
	}
	if dto.Policy.AuthenticationProviderId == "" {
		dto.Policy.AuthenticationProviderId = "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider"
	}
	if dto.Policy.PasswordResetProviderId == "" {
		dto.Policy.PasswordResetProviderId = "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider"
	}
	if dto.Policy.SyncPlayAccess == "" {
		dto.Policy.SyncPlayAccess = "CreateAndJoinGroups"
	}
	if u.MaxParentalRating > 0 {
		mr := u.MaxParentalRating
		dto.Policy.MaxParentalRating = &mr
	}
	if u.LastLoginAt > 0 {
		s := formatISO(u.LastLoginAt)
		dto.LastLoginDate = &s
	}
	if u.LastActivityAt > 0 {
		s := formatISO(u.LastActivityAt)
		dto.LastActivityDate = &s
	}
	return dto
}

func nonNilStringSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
func toSessionDto(sess *store.Session, u *store.User, serverID string) SessionInfoDto {
	client := sess.Client
	if client == "" {
		client = "TektifinClient"
	}
	dev := sess.Device
	if dev == "" {
		dev = "Device"
	}
	devID := sess.DeviceID
	if devID == "" {
		devID = sess.Token[:16]
	}
	ver := sess.Version
	if ver == "" {
		ver = "1.0"
	}
	// store.Session has no additional-user, queue, remote-endpoint, device-type,
	// pause, playlist, or transcode state; keep those fields empty here.
	lastSeen := formatISO(sess.LastSeenAt)
	return SessionInfoDto{
		Id:                       sess.Token[:32],
		UserId:                   u.ID,
		UserName:                 u.Username,
		AdditionalUsers:          []SessionUserInfo{},
		Client:                   client,
		LastActivityDate:         lastSeen,
		LastPlaybackCheckIn:      lastSeen,
		DeviceName:               dev,
		DeviceId:                 devID,
		ApplicationVersion:       ver,
		IsActive:                 true,
		SupportsMediaControl:     false,
		PlayableMediaTypes:       []string{},
		SupportedCommands:        []string{},
		Capabilities:             defaultP14aClientCapabilities(),
		ServerId:                 serverID,
		NowPlayingQueue:          []QueueItem{},
		NowPlayingQueueFullItems: []BaseItemDto{},
		PlayState: &PlayerStateInfo{
			PlaybackOrder: "Default",
			RepeatMode:    "RepeatNone",
		},
		UserPrimaryImageTag: u.AvatarTag,
	}
}

func toLibraryDto(lib store.Library, serverID string) BaseItemDto {
	return BaseItemDto{
		Name:              lib.Name,
		ServerId:          serverID,
		Id:                lib.ID,
		Etag:              lib.Etag,
		SortName:          store.SortName(lib.Name),
		Type:              "CollectionFolder",
		CollectionType:    lib.CollectionType,
		IsFolder:          true,
		LocationType:      "FileSystem",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData: UserItemDataDto{
			Key:    lib.ID,
			ItemId: lib.ID,
		},
	}
}

func toPlaylistDto(pl store.Playlist, serverID string) BaseItemDto {
	cc := pl.ItemCount
	mediaType := pl.MediaType
	if mediaType == "" {
		mediaType = "Video"
	}
	return BaseItemDto{
		Name:               pl.Name,
		ServerId:           serverID,
		Id:                 pl.ID,
		DateCreated:        formatISO(pl.CreatedAt),
		SortName:           store.SortName(pl.Name),
		Overview:           pl.Overview,
		Type:               "Playlist",
		MediaType:          mediaType,
		IsFolder:           true,
		ChildCount:         &cc,
		RecursiveItemCount: &cc,
		LocationType:       "FileSystem",
		Genres:             []string{},
		ProviderIds:        map[string]string{},
		ImageTags:          map[string]string{},
		BackdropImageTags:  []string{},
		CanDelete:          true,
		UserData:           UserItemDataDto{Key: pl.ID, ItemId: pl.ID},
	}
}

func toCollectionDto(col store.Collection, serverID string) BaseItemDto {
	cc := col.ItemCount
	imgTags := map[string]string{}
	blur := map[string]map[string]string{}
	if col.PrimaryImageTag != "" {
		imgTags["Primary"] = col.PrimaryImageTag
		if col.PrimaryBlurHash != "" {
			blur["Primary"] = map[string]string{col.PrimaryImageTag: col.PrimaryBlurHash}
		}
	}
	return BaseItemDto{
		Name:               col.Name,
		ServerId:           serverID,
		Id:                 col.ID,
		DateCreated:        formatISO(col.CreatedAt),
		SortName:           col.SortName,
		Overview:           col.Overview,
		Type:               "BoxSet",
		ParentId:           store.DeterministicID("virtual:collections"),
		IsFolder:           true,
		LockData:           col.IsLocked,
		ChildCount:         &cc,
		RecursiveItemCount: &cc,
		LocationType:       "FileSystem",
		Genres:             []string{},
		ProviderIds:        map[string]string{},
		ImageTags:          imgTags,
		BackdropImageTags:  []string{},
		ImageBlurHashes:    blur,
		UserData:           UserItemDataDto{Key: col.ID, ItemId: col.ID},
	}
}

func toUpcomingEpisodeDto(u store.UpcomingEpisode, serverID string) BaseItemDto {
	sn, en := u.SeasonNum, u.EpisodeNum
	id := store.DeterministicID(fmt.Sprintf("upcoming:%s:S%dE%d", u.SeriesID, u.SeasonNum, u.EpisodeNum))
	dto := BaseItemDto{
		Name:              u.Name,
		ServerId:          serverID,
		Id:                id,
		Overview:          u.Overview,
		PremiereDate:      normalizePremiereISO(u.AirDate),
		ParentIndexNumber: &sn,
		IndexNumber:       &en,
		SeriesId:          u.SeriesID,
		SeriesName:        u.SeriesName,
		Type:              "Episode",
		MediaType:         "Video",
		LocationType:      "Virtual",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	}
	if parsed, err := time.Parse("2006-01-02", u.AirDate); err == nil {
		year := parsed.Year()
		dto.ProductionYear = &year
	}
	return dto
}

func toBaseItemDto(it *store.Item, serverID string, includeMediaSources bool) BaseItemDto {
	return toBaseItemDtoForUser(it, serverID, includeMediaSources, nil, nil)
}

func toBaseItemDtoForUser(it *store.Item, serverID string, includeMediaSources bool, u *store.User, sp *store.SeriesPref) BaseItemDto {
	isFolder := it.Kind == "Series" || it.Kind == "Season"
	dto := BaseItemDto{
		Name:                  it.Name,
		OriginalTitle:         it.OriginalTitle,
		ServerId:              serverID,
		Id:                    it.ID,
		Etag:                  fmt.Sprintf("%d", it.UpdatedAt),
		DateCreated:           formatISO(it.CreatedAt),
		SortName:              it.SortName,
		Overview:              it.Overview,
		Genres:                it.Genres,
		OfficialRating:        it.OfficialRating,
		ProviderIds:           it.ProviderIDs,
		IsFolder:              isFolder,
		ParentId:              it.ParentID,
		Type:                  it.Kind,
		Status:                it.Status,
		SeriesName:            it.SeriesName,
		SeriesId:              it.SeriesID,
		SeasonId:              it.SeasonID,
		SeasonName:            it.SeasonName,
		SeriesPrimaryImageTag: it.SeriesPrimaryTag,
		ImageTags:             map[string]string{},
		BackdropImageTags:     []string{},
		LocationType:          "FileSystem",
		CanDownload:           !isFolder,
		UserData:              toUserDataDto(it),
	}
	if dto.Genres == nil {
		dto.Genres = []string{}
	}
	for _, g := range dto.Genres {
		dto.GenreItems = append(dto.GenreItems, NameGuidPair{Name: g, Id: store.DeterministicID("genre:" + strings.ToLower(g))})
	}
	for _, st := range it.Studios {
		dto.Studios = append(dto.Studios, NameGuidPair{Name: st, Id: store.DeterministicID("studio:" + strings.ToLower(st))})
	}
	if dto.ProviderIds == nil {
		dto.ProviderIds = map[string]string{}
	}
	if it.Tagline != "" {
		dto.Taglines = []string{it.Tagline}
	}
	year := it.Year
	if year == 0 {
		premiere := strings.TrimSpace(it.PremiereDate)
		if len(premiere) >= 10 {
			if parsed, err := time.Parse("2006-01-02", premiere[:10]); err == nil {
				year = parsed.Year()
			}
		}
	}
	if year > 0 {
		dto.ProductionYear = &year
	}
	if it.Rating > 0 {
		r := it.Rating
		dto.CommunityRating = &r
	}
	if it.PremiereDate != "" {
		dto.PremiereDate = normalizePremiereISO(it.PremiereDate)
	}
	if it.RuntimeTicks > 0 {
		rt := it.RuntimeTicks
		dto.RunTimeTicks = &rt
	}
	if it.ChildCount > 0 {
		cc := it.ChildCount
		dto.ChildCount = &cc
		dto.RecursiveItemCount = &cc
	}

	switch it.Kind {
	case "Season":
		sn := it.SeasonNum
		dto.IndexNumber = &sn
		if it.PrimaryImageTag == "" && it.ThumbURL != "" {
			dto.ImageTags["Primary"] = "lazy"
		} else if it.SeriesID != "" && it.SeriesPrimaryTag != "" && it.PrimaryImageTag == "" {
			dto.ImageTags["Primary"] = it.SeriesPrimaryTag
		}
	case "Episode":
		sn := it.SeasonNum
		en := it.EpisodeNum
		dto.ParentIndexNumber = &sn
		dto.IndexNumber = &en
		if it.EpisodeEndNum > it.EpisodeNum {
			end := it.EpisodeEndNum
			dto.IndexNumberEnd = &end
		}
		dto.MediaType = "Video"
		dto.VideoType = "VideoFile"
		dto.Container = it.Container
		dto.Path = it.RelPath
		if it.PrimaryImageTag == "" && it.ThumbURL != "" {
			// Signal client to fetch /Items/{id}/Images/Primary which lazily caches the TVMaze episode still!
			dto.ImageTags["Primary"] = "lazy"
		} else if it.SeriesID != "" && it.SeriesPrimaryTag != "" && it.PrimaryImageTag == "" {
			dto.ImageTags["Primary"] = it.SeriesPrimaryTag
		}
	case "Movie":
		dto.MediaType = "Video"
		dto.VideoType = "VideoFile"
		dto.Container = it.Container
		dto.Path = it.RelPath
	case "Trailer":
		dto.MediaType = "Video"
		dto.VideoType = "VideoFile"
		dto.Container = it.Container
		dto.Path = it.RelPath
	case "Extra":
		// Jellyfin models every scanned extra as a Video item tagged with an ExtraType.
		dto.Type = "Video"
		dto.MediaType = "Video"
		dto.VideoType = "VideoFile"
		dto.ExtraType = "Featurette"
		dto.Container = it.Container
		dto.Path = it.RelPath
	case "ThemeVideo":
		dto.Type = "Video"
		dto.MediaType = "Video"
		dto.VideoType = "VideoFile"
		dto.Container = it.Container
		dto.Path = it.RelPath
	case "ThemeSong":
		dto.Type = "Audio"
		dto.MediaType = "Audio"
		dto.Container = it.Container
		dto.Path = it.RelPath
	}

	if it.PrimaryImageTag != "" {
		dto.ImageTags["Primary"] = it.PrimaryImageTag
	}
	if it.ThumbImageTag != "" {
		dto.ImageTags["Thumb"] = it.ThumbImageTag
	}
	if it.LogoImageTag != "" {
		dto.ImageTags["Logo"] = it.LogoImageTag
	}
	if it.BackdropImageTag != "" {
		dto.BackdropImageTags = []string{it.BackdropImageTag}
	}
	if it.PrimaryBlurHash != "" || it.BackdropBlurHash != "" {
		dto.ImageBlurHashes = map[string]map[string]string{}
		if it.PrimaryImageTag != "" && it.PrimaryBlurHash != "" {
			dto.ImageBlurHashes["Primary"] = map[string]string{it.PrimaryImageTag: it.PrimaryBlurHash}
		}
		if it.BackdropImageTag != "" && it.BackdropBlurHash != "" {
			dto.ImageBlurHashes["Backdrop"] = map[string]string{it.BackdropImageTag: it.BackdropBlurHash}
		}
	}
	if len(it.Tags) > 0 {
		dto.Tags = it.Tags
	}
	for _, ch := range it.Chapters {
		dto.Chapters = append(dto.Chapters, ChapterDto{
			StartPositionTicks: ch.StartTicks,
			Name:               ch.Name,
			ImageDateModified:  chapterImageDateModifiedSentinel,
		})
	}
	for _, p := range it.People {
		pd := PersonDto{
			Name: p.Name,
			Id:   store.DeterministicID("person:" + strings.ToLower(p.Name)),
			Role: p.Role,
			Type: p.Type,
		}
		if p.ImageURL != "" {
			pd.PrimaryImageTag = "lazy"
		}
		dto.People = append(dto.People, pd)
	}

	if !isFolder && (includeMediaSources || len(it.Streams) > 0) {
		sources := buildMediaSources(it, u, sp)
		if it.Kind == "ThemeSong" {
			// Theme songs are audio: native clients fetch them from the audio route,
			// and /Videos/{id}/stream would hand them a video content type.
			for i := range sources {
				sources[i].DirectStreamUrl = fmt.Sprintf("/Audio/%s/stream?Static=true", it.ID)
			}
		}
		dto.MediaSources = sources
		if len(sources) > 0 {
			dto.MediaStreams = sources[0].MediaStreams
			for _, s := range sources[0].MediaStreams {
				if s.Type == "Subtitle" {
					dto.HasSubtitles = true
					break
				}
			}
		}
	}
	return dto
}

func buildMediaSources(it *store.Item, u *store.User, sp *store.SeriesPref) []MediaSourceInfo {
	primary := buildSingleMediaSource(it.ID, it.ID, it.Name, it.RelPath, it.Container, it.SizeBytes, it.MtimeUnix, it.RuntimeTicks, it.Streams, u, sp)
	out := []MediaSourceInfo{primary}
	for _, v := range it.Versions {
		out = append(out, buildSingleMediaSource(it.ID, v.ID, v.Name, v.RelPath, v.Container, v.SizeBytes, v.MtimeUnix, v.RuntimeTicks, v.Streams, u, sp))
	}
	return out
}

func buildSingleMediaSource(itemID, sourceID, fallbackName, relPath, container string, sizeBytes, mtimeUnix, runtimeTicks int64, streams []store.MediaStream, u *store.User, sp *store.SeriesPref) MediaSourceInfo {
	if container == "" {
		container = "mkv"
	}
	name := path.Base(relPath)
	if name == "" || name == "." {
		name = fallbackName
	}

	msDtos := make([]MediaStreamDto, 0, len(streams))
	for _, s := range streams {
		sd := MediaStreamDto{
			Codec:        s.Codec,
			Language:     s.Language,
			Title:        s.Title,
			DisplayTitle: s.DisplayTitle,
			IsDefault:    s.IsDefault,
			IsForced:     s.IsForced,
			Type:         s.StreamType,
			Index:        s.StreamIndex,
			IsExternal:   s.IsExternal,
		}
		if s.Width > 0 {
			w := s.Width
			sd.Width = &w
		}
		if s.Height > 0 {
			h := s.Height
			sd.Height = &h
		}
		if s.BitDepth > 0 {
			bd := s.BitDepth
			sd.BitDepth = &bd
		}
		if s.FrameRate > 0 {
			fr := s.FrameRate
			sd.AverageFrameRate = &fr
			sd.RealFrameRate = &fr
		}
		if s.VideoRange != "" {
			sd.VideoRange = s.VideoRange
			sd.VideoRangeType = s.VideoRangeType
		}
		if s.Channels > 0 {
			ch := s.Channels
			sd.Channels = &ch
		}
		if s.ChannelLayout != "" {
			sd.ChannelLayout = s.ChannelLayout
		}
		if s.SampleRate > 0 {
			sr := s.SampleRate
			sd.SampleRate = &sr
		}
		if s.StreamType == "Subtitle" {
			// Official emits Codec="webvtt" (the ffprobe name) for WebVTT-in-MKV
			// while the local probe normalizes it to "vtt"; both spellings count
			// as text subtitles.
			sd.IsTextSubtitleStream = s.Codec == "subrip" || s.Codec == "ass" || s.Codec == "vtt" || s.Codec == "webvtt" || s.Codec == "mov_text"
			if s.IsExternal {
				ext := strings.TrimPrefix(strings.ToLower(path.Ext(s.ExternalRelPath)), ".")
				if ext == "" {
					ext = "srt"
				}
				sd.DeliveryMethod = "External"
				sd.DeliveryUrl = fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/0/Stream.%s", itemID, sourceID, s.StreamIndex, ext)
				sd.Path = s.ExternalRelPath
			} else {
				sd.DeliveryMethod = "Embed"
			}
		}
		stampMediaStreamDefaultsP17(&sd, s, container)
		msDtos = append(msDtos, sd)
	}

	defAudio, defSub := pickPreferredStreams(streams, u, sp)

	var bitrate int64
	if runtimeTicks > 0 && sizeBytes > 0 {
		secs := float64(runtimeTicks) / 10_000_000.0
		if secs > 0 {
			bitrate = int64((float64(sizeBytes) * 8.0) / secs)
		}
	}

	msi := MediaSourceInfo{
		Protocol:                   "File",
		Id:                         sourceID,
		Path:                       relPath,
		Type:                       "Default",
		Container:                  container,
		Size:                       sizeBytes,
		Name:                       name,
		ETag:                       fmt.Sprintf("%d", mtimeUnix),
		SupportsTranscoding:        false,
		SupportsDirectStream:       true,
		SupportsDirectPlay:         true,
		SupportsProbing:            true,
		VideoType:                  "VideoFile",
		MediaStreams:               msDtos,
		MediaAttachments:           []any{},
		Formats:                    []string{},
		Bitrate:                    bitrate,
		DefaultAudioStreamIndex:    defAudio,
		DefaultSubtitleStreamIndex: defSub,
		DirectStreamUrl:            fmt.Sprintf("/Videos/%s/stream?Static=true&mediaSourceId=%s", itemID, sourceID),
	}
	if runtimeTicks > 0 {
		rt := runtimeTicks
		msi.RunTimeTicks = &rt
	}
	stampDirectPlaySourceFieldsP17(&msi)
	return msi
}

// pickPreferredStreams chooses Audio & Subtitle defaults honoring:
// 1) Per-series remembered track preference -> 2) User language preference -> 3) Container default flag.
func pickPreferredStreams(streams []store.MediaStream, u *store.User, sp *store.SeriesPref) (*int, *int) {
	wantAudio := ""
	wantSub := ""
	subMode := "Default"
	subOff := false
	if u != nil {
		wantAudio = strings.ToLower(strings.TrimSpace(u.AudioLang))
		wantSub = strings.ToLower(strings.TrimSpace(u.SubtitleLang))
		if u.SubtitleMode != "" {
			subMode = u.SubtitleMode
		}
	}
	if sp != nil {
		if sp.AudioLang != "" {
			wantAudio = sp.AudioLang
		}
		if sp.SubtitleOff {
			subOff = true
		} else if sp.SubtitleLang != "" {
			wantSub = sp.SubtitleLang
		}
	}

	defAudio := pickAudioStream(streams, wantAudio)
	if subOff || strings.EqualFold(subMode, "None") {
		return defAudio, nil
	}

	switch {
	case strings.EqualFold(subMode, "OnlyForced"):
		return defAudio, pickForcedSubtitle(streams, wantSub)
	case strings.EqualFold(subMode, "Smart"):
		return defAudio, pickSmartSubtitle(streams, defAudio, wantAudio, wantSub)
	case strings.EqualFold(subMode, "Always"):
		if idx := pickSubtitleByLang(streams, wantSub); idx != nil {
			return defAudio, idx
		}
		return defAudio, firstSubtitle(streams)
	default:
		if idx := pickSubtitleByLang(streams, wantSub); idx != nil {
			return defAudio, idx
		}
		return defAudio, pickDefaultSubtitle(streams)
	}
}

// pickAudioStream prefers the requested language, otherwise the container
// default track, otherwise the first audio track.
func pickAudioStream(streams []store.MediaStream, wantAudio string) *int {
	if wantAudio != "" {
		for _, s := range streams {
			if s.StreamType == "Audio" && langMatches(s.Language, wantAudio) {
				idx := s.StreamIndex
				return &idx
			}
		}
	}
	var fallback *int
	for _, s := range streams {
		if s.StreamType != "Audio" {
			continue
		}
		if s.IsDefault {
			idx := s.StreamIndex
			return &idx
		}
		if fallback == nil {
			idx := s.StreamIndex
			fallback = &idx
		}
	}
	return fallback
}

// pickSubtitleByLang picks a non-forced subtitle in the preferred language,
// preferring external sidecars and container defaults.
func pickSubtitleByLang(streams []store.MediaStream, wantSub string) *int {
	if wantSub == "" {
		return nil
	}
	var fallback *int
	for _, s := range streams {
		if s.StreamType != "Subtitle" || s.IsForced || !langMatches(s.Language, wantSub) {
			continue
		}
		idx := s.StreamIndex
		if s.IsExternal || s.IsDefault {
			return &idx
		}
		if fallback == nil {
			fallback = &idx
		}
	}
	return fallback
}

func pickForcedSubtitle(streams []store.MediaStream, wantSub string) *int {
	for _, s := range streams {
		if s.StreamType != "Subtitle" || !s.IsForced {
			continue
		}
		if wantSub == "" || langMatches(s.Language, wantSub) {
			idx := s.StreamIndex
			return &idx
		}
	}
	return nil
}

func firstSubtitle(streams []store.MediaStream) *int {
	for _, s := range streams {
		if s.StreamType == "Subtitle" {
			idx := s.StreamIndex
			return &idx
		}
	}
	return nil
}

func pickDefaultSubtitle(streams []store.MediaStream) *int {
	for _, s := range streams {
		if s.StreamType == "Subtitle" && (s.IsDefault || s.IsForced) {
			idx := s.StreamIndex
			return &idx
		}
	}
	return nil
}

// pickSmartSubtitle implements Jellyfin's Smart mode: full dialogue subtitles
// only when the chosen audio track is not in the user's preferred language.
func pickSmartSubtitle(streams []store.MediaStream, defAudio *int, wantAudio, wantSub string) *int {
	audioLang := ""
	if defAudio != nil {
		for _, s := range streams {
			if s.StreamType == "Audio" && s.StreamIndex == *defAudio {
				audioLang = s.Language
				break
			}
		}
	}
	reference := wantAudio
	if reference == "" {
		reference = wantSub
	}
	if reference == "" || langMatches(audioLang, reference) {
		// Audio already in the wanted language: forced subtitles only.
		if wantSub == "" {
			for _, s := range streams {
				if s.StreamType == "Subtitle" && s.IsForced && s.IsDefault {
					idx := s.StreamIndex
					return &idx
				}
			}
			return nil
		}
		return pickForcedSubtitle(streams, wantSub)
	}
	if idx := pickSubtitleByLang(streams, wantSub); idx != nil {
		return idx
	}
	return pickForcedSubtitle(streams, wantSub)
}

// langAliases maps ISO 639-1 codes to every 639-2/B and 639-2/T alias; the table
// doubles as the canonical form for language comparisons.
var langAliases = map[string]string{
	"en": "en", "eng": "en",
	"ja": "ja", "jpn": "ja",
	"ro": "ro", "rum": "ro", "ron": "ro",
	"es": "es", "spa": "es",
	"fr": "fr", "fre": "fr", "fra": "fr",
	"de": "de", "ger": "de", "deu": "de",
	"it": "it", "ita": "it",
	"pt": "pt", "por": "pt",
	"ko": "ko", "kor": "ko",
	"zh": "zh", "zho": "zh", "chi": "zh",
	"ru": "ru", "rus": "ru",
	"pl": "pl", "pol": "pl",
	"nl": "nl", "nld": "nl", "dut": "nl",
	"sv": "sv", "swe": "sv",
	"no": "no", "nor": "no",
	"da": "da", "dan": "da",
	"fi": "fi", "fin": "fi",
	"cs": "cs", "ces": "cs", "cze": "cs",
	"hu": "hu", "hun": "hu",
	"tr": "tr", "tur": "tr",
	"ar": "ar", "ara": "ar",
	"hi": "hi", "hin": "hi",
	"uk": "uk", "ukr": "uk",
	"el": "el", "ell": "el", "gre": "el",
	"he": "he", "heb": "he",
	"th": "th", "tha": "th",
	"vi": "vi", "vie": "vi",
	"id": "id", "ind": "id",
}

// langMatches compares two media language tags, accepting ISO 639-1 and 639-2/B/T
// spellings of the same language (en == eng, ro == rum == ron).
func langMatches(a, b string) bool {
	na, nb := normalizeLangTag(a), normalizeLangTag(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ca, okA := langAliases[na]
	cb, okB := langAliases[nb]
	return okA && okB && ca == cb
}

// normalizeLangTag lowercases a tag and drops any region or script subtag.
func normalizeLangTag(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if i := strings.IndexAny(tag, "-_"); i > 0 {
		tag = tag[:i]
	}
	return tag
}

func toUserDataDto(it *store.Item) UserItemDataDto {
	dto := UserItemDataDto{
		Key:    it.ID,
		ItemId: it.ID,
	}
	if it.UserData == nil {
		return dto
	}
	ud := it.UserData
	dto.PlaybackPositionTicks = ud.PositionTicks
	dto.PlayCount = ud.PlayCount
	dto.IsFavorite = ud.IsFavorite
	dto.Rating = ud.Rating
	// Jellyfin's Likes getter is derived from Rating, including for legacy rows
	// whose independently stored likes value is stale.
	if ud.Rating != nil {
		likes := *ud.Rating >= 6.5
		dto.Likes = &likes
	}
	dto.Played = ud.Played
	dto.PlayedPercentage = ud.PlayedPercentage
	if it.Kind == "Series" || it.Kind == "Season" {
		u := ud.UnplayedItemCount
		dto.UnplayedItemCount = &u
	}
	if ud.LastPlayedAt > 0 {
		s := formatISO(ud.LastPlayedAt)
		dto.LastPlayedDate = &s
	}
	return dto
}

func formatISO(unixSec int64) string {
	if unixSec <= 0 {
		return time.Now().UTC().Format("2006-01-02T15:04:05.0000000Z")
	}
	return time.Unix(unixSec, 0).UTC().Format("2006-01-02T15:04:05.0000000Z")
}

func normalizePremiereISO(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 10 && s[4] == '-' && s[7] == '-' {
		return s + "T00:00:00.0000000Z"
	}
	return s
}

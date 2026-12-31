using System.Text.Json;
using System.Text.Json.Serialization;

namespace Bounce.Models;

public static class EngineConstants
{
    public const int MaximumNameLength = 128;
    public const int MaximumMessageCharacters = 15000;
    public const int MaximumNotesCharacters = 15000;
    public const long EmbeddedFileLimit = 20L * 1024 * 1024;
    public const int DefaultThreadHistoryPageSize = 200;
    public const long MutedForever = -1;

    public const int OnlyAutoJoinGroupsWithNoNewUsers = 0;
    public const int NeverAutoJoinGroups = 1;
    public const int AlwaysAutoJoinGroups = 2;

    public const string NilId = "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000";

    public const string TypeDirectMessage = "DirectMessage";
    public const string TypeUpdateDM = "UpdateDM";
    public const string TypeGroupMessage = "GroupMessage";
    public const string TypeUpdateGroup = "UpdateGroup";
    public const string TypeGroupCreation = "GroupCreation";
    public const string TypeUpdateUser = "UpdateUser";

    public const string NotificationDirectMessage = "DirectMessage";
    public const string NotificationGroupMessage = "GroupMessage";
    public const string NotificationGroupAdded = "GroupAdded";
    public const string NotificationGroupInvited = "GroupInvited";

    public const string ErrorPasswordRequired = "PasswordRequired";
    public const string ErrorWrongPassword = "WrongPassword";
    public const string ErrorKeystoreSecretMissing = "KeystoreSecretMissing";
    public const string ErrorKeystoreUnavailable = "KeystoreUnavailable";
    public const string ErrorKeyFileMissing = "KeyFileMissing";
    public const string ErrorKeyFileDamaged = "KeyFileDamaged";
    public const string ErrorWrongRecoveryCode = "WrongRecoveryCode";
    public const string ErrorMistypedRecoveryCode = "MistypedRecoveryCode";
    public const string ErrorNoRecoveryCode = "NoRecoveryCode";
    public const string ErrorInstallUnwrapped = "InstallUnwrapped";
    public const string ErrorRollUnfinished = "RollUnfinished";
    public const string ErrorSyncRequestCancelled = "SyncRequestCancelled";
    public const string ErrorFileTooBig = "FileTooBig";
    public const string ErrorFileEmpty = "FileEmpty";

    public static bool IsEmptyId(string? id) =>
        string.IsNullOrEmpty(id) || string.Equals(id, NilId, StringComparison.OrdinalIgnoreCase);

    public static readonly JsonSerializerOptions JsonOptions = new()
    {
        PropertyNameCaseInsensitive = true,
        DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull,
    };
}

public sealed class StatusErrorDto
{
    public string? Code { get; set; }
    public string? Error { get; set; }
}

public sealed class SecurityStatusDto
{
    public bool KeystoreUsed { get; set; }
    public bool PasswordSet { get; set; }
    public long RecoveryCodeCreatedAt { get; set; }
}

public sealed class SettingsDto
{
    public long DefaultGroupRetention { get; set; }
    public bool DefaultSendReadReceipts { get; set; }
    public bool DefaultSendTypingIndicators { get; set; }
    public bool NewGroupRestrictUserManagement { get; set; }
    public bool NewGroupRestrictGroupEdits { get; set; }
    public bool NewGroupRestrictPosting { get; set; }
    public int AutoJoinGroups { get; set; }
    public long DefaultDMRetention { get; set; }
}

public sealed class DMStateDto
{
    public bool Open { get; set; }
    public long Retention { get; set; }
    public long MutedUntil { get; set; }
    public long LastActivity { get; set; }
    public bool OverrideReadReceiptSetting { get; set; }
    public bool ReadReceiptsEnabled { get; set; }
    public bool OverrideTypingIndicatorSetting { get; set; }
    public bool TypingIndicatorsEnabled { get; set; }
    public long LastOpened { get; set; }
}

public sealed class UserDto
{
    public string ID { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public List<string>? Images { get; set; }
    public DMStateDto? State { get; set; }
    public long IntroductionTime { get; set; }
    public string Alias { get; set; } = string.Empty;
    public string Notes { get; set; } = string.Empty;
    public bool Blocked { get; set; }

    public string LatestImageId => Images is { Count: > 0 } ? Images[^1] : string.Empty;
}

public sealed class ListenerDto
{
    public string Network { get; set; } = string.Empty;
    public string Address { get; set; } = string.Empty;
    public long Timestamp { get; set; }
}

public sealed class DeviceDto
{
    public string ID { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public List<ListenerDto>? Listeners { get; set; }
    public long LastSeen { get; set; }
    public long CreatedAt { get; set; }
    public bool Local { get; set; }
    public bool Encrypted { get; set; }
    public bool Online { get; set; }

    public string PrimaryAddress =>
        Listeners is { Count: > 0 } && !string.IsNullOrWhiteSpace(Listeners[0].Address)
            ? Listeners[0].Address
            : ID;
}

public sealed class FileAttachmentDto
{
    public string ID { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public long Size { get; set; }
    public double Progress { get; set; }
}

public sealed class ImageAttachmentDto
{
    public string ID { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public long Size { get; set; }
    public int Width { get; set; }
    public int Height { get; set; }
    public string BlurHash { get; set; } = string.Empty;
}

public sealed class ReadReceiptDto
{
    public string ID { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public string Target { get; set; } = string.Empty;
}

public sealed class MessageDto
{
    public string ID { get; set; } = string.Empty;
    public string Author { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public long WrittenAt { get; set; }
    public long SavedAt { get; set; }
    public long ExpiresAt { get; set; }
    public string Text { get; set; } = string.Empty;
    public bool Seen { get; set; }
    public bool Undeliverable { get; set; }
    public List<ImageAttachmentDto>? ImageAttachments { get; set; }
    public List<FileAttachmentDto>? FileAttachments { get; set; }
    public List<ReadReceiptDto>? ReadReceipts { get; set; }
    public List<string>? DeliveredTo { get; set; }
    public string? ActionID { get; set; }
}

public sealed class GroupDto
{
    public string ID { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public List<string>? Images { get; set; }
    public List<UserDto>? Users { get; set; }
    public List<string>? Admins { get; set; }
    public List<UserDto>? Invites { get; set; }
    public string InvitedBy { get; set; } = string.Empty;
    public long InvitedAt { get; set; }
    public long AcceptedAt { get; set; }
    public List<string>? BlockedUsers { get; set; }
    public long Retention { get; set; }
    public long MutedUntil { get; set; }
    public long LastActivity { get; set; }
    public string CreatedBy { get; set; } = string.Empty;
    public long CreatedAt { get; set; }
    public bool RestrictUserManagement { get; set; }
    public bool RestrictGroupEdits { get; set; }
    public bool RestrictPosting { get; set; }
    public bool OverrideReadReceiptSetting { get; set; }
    public bool ReadReceiptsEnabled { get; set; }
    public bool OverrideTypingIndicatorSetting { get; set; }
    public bool TypingIndicatorsEnabled { get; set; }
    public long LastOpened { get; set; }

    public string LatestImageId => Images is { Count: > 0 } ? Images[^1] : string.Empty;
    public bool IsPendingInvite => InvitedAt != 0 && AcceptedAt == 0;
}

public sealed class UpdateDMRetentionDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public long Retention { get; set; }
}

public sealed class UpdateDMClearHistoryDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public long ClearTime { get; set; }
}

public sealed class UpdateGroupRetentionDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public long Retention { get; set; }
}

public sealed class UpdateGroupNameDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public string Name { get; set; } = string.Empty;
}

public sealed class UpdateGroupInviteUserDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public UserDto? User { get; set; }
}

public sealed class UpdateGroupRemoveUserDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public string User { get; set; } = string.Empty;
}

public sealed class UpdateGroupClearHistoryDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public long ClearTime { get; set; }
}

public sealed class UpdateGroupUserTargetDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
    public string UserID { get; set; } = string.Empty;
}

public sealed class UpdateGroupActorOnlyDto
{
    public string ID { get; set; } = string.Empty;
    public string Thread { get; set; } = string.Empty;
    public string Actor { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public bool Seen { get; set; }
}

public sealed class UpdateUserUpdateNameDto
{
    public string ID { get; set; } = string.Empty;
    public string User { get; set; } = string.Empty;
    public string OldName { get; set; } = string.Empty;
    public string Name { get; set; } = string.Empty;
    public long Timestamp { get; set; }
}

public sealed class UpdateUserUpdateImageDto
{
    public string ID { get; set; } = string.Empty;
    public string User { get; set; } = string.Empty;
    public long Timestamp { get; set; }
}

public sealed class FileProgressDto
{
    public string ID { get; set; } = string.Empty;
    public double Progress { get; set; }
}

public sealed class DraftDto
{
    public string Thread { get; set; } = string.Empty;
    public string Text { get; set; } = string.Empty;
}

public sealed class HistoryCursorDto
{
    public long Timestamp { get; set; }
    public long SavedAt { get; set; }
    public string ID { get; set; } = string.Empty;

    public bool IsSet => Timestamp != 0 || SavedAt != 0 || !EngineConstants.IsEmptyId(ID);
}

public sealed class ThreadHistoryStateDto
{
    public string Thread { get; set; } = string.Empty;
    public bool IsGroup { get; set; }
    public int UnreadCount { get; set; }
    public bool HasMore { get; set; }
    public HistoryCursorDto? NextCursor { get; set; }
}

public sealed class BulkUpdateDto
{
    public string Source { get; set; } = string.Empty;
    public List<string>? Seen { get; set; }
    public Dictionary<string, List<MessageDto>?>? GroupMessages { get; set; }
    public Dictionary<string, List<MessageDto>?>? DirectMessages { get; set; }
    public Dictionary<string, List<ReadReceiptDto>?>? ReadReceipts { get; set; }
}

public sealed class InitialStateDto
{
    public bool DeviceRevoked { get; set; }
    public bool NetworkOnline { get; set; }
    public SecurityStatusDto? SecurityStatus { get; set; }
    public UserDto? Profile { get; set; }
    public SettingsDto? Settings { get; set; }
    public List<DeviceDto>? SyncDevices { get; set; }
    public List<UserDto>? Users { get; set; }
    public List<GroupDto>? Groups { get; set; }
    public List<MessageDto>? DirectMessages { get; set; }
    public List<UpdateDMRetentionDto>? UpdateDMRetentions { get; set; }
    public List<UpdateDMClearHistoryDto>? UpdateDMClearHistories { get; set; }
    public List<MessageDto>? GroupMessages { get; set; }
    public List<UpdateGroupRetentionDto>? UpdateGroupRetentions { get; set; }
    public List<UpdateGroupNameDto>? UpdateGroupNames { get; set; }
    public List<UpdateGroupInviteUserDto>? UpdateGroupInvitedUsers { get; set; }
    public List<UpdateGroupRemoveUserDto>? UpdateGroupRemoveUsers { get; set; }
    public List<UpdateGroupClearHistoryDto>? UpdateGroupClearHistories { get; set; }
    public List<UpdateGroupUserTargetDto>? UpdateGroupAdminPromotions { get; set; }
    public List<UpdateGroupUserTargetDto>? UpdateGroupAdminDemotions { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupUserManagementsRestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupUserManagementsUnrestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupEditsRestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupEditsUnrestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupPostingsRestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupPostingsUnrestricted { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupUserBlockedGroups { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupUserChangedGroupImages { get; set; }
    public List<UpdateGroupUserTargetDto>? UpdateGroupRevokedInvites { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupAcceptedInvites { get; set; }
    public List<UpdateGroupActorOnlyDto>? UpdateGroupRejectedInvites { get; set; }
    public List<UpdateUserUpdateNameDto>? UpdateUserUpdateNames { get; set; }
    public List<UpdateUserUpdateImageDto>? UpdateUserUpdateImages { get; set; }
    public List<FileProgressDto>? FileProgress { get; set; }
    public List<DraftDto>? Drafts { get; set; }
    public List<ThreadHistoryStateDto>? ThreadStates { get; set; }
}

// Event-specific envelopes
public sealed class ProfileSetDto { public UserDto? User { get; set; } public DeviceDto? Device { get; set; } }
public sealed class SyncDeviceRequestAcceptedDto { public UserDto? User { get; set; } public List<DeviceDto>? Devices { get; set; } public bool References { get; set; } }
public sealed class PeerEventDto { public string Peer { get; set; } = string.Empty; }
public sealed class SyncRefusedDto { public string Reason { get; set; } = string.Empty; }
public sealed class InitialSyncProgressDto { public int Completed { get; set; } public int Total { get; set; } }
public sealed class IdEventDto { public string ID { get; set; } = string.Empty; }
public sealed class DeviceRenamedDto { public string ID { get; set; } = string.Empty; public string Name { get; set; } = string.Empty; }
public sealed class DeviceLastSeenDto { public string ID { get; set; } = string.Empty; public long LastSeen { get; set; } }
public sealed class DeviceListenerAddedDto { public string DeviceID { get; set; } = string.Empty; public ListenerDto? Listener { get; set; } }
public sealed class SetDMStateDto { public string ID { get; set; } = string.Empty; public DMStateDto? State { get; set; } }
public sealed class GroupActorEventDto { public string Group { get; set; } = string.Empty; public string Actor { get; set; } = string.Empty; }
public sealed class MessageDeliveredDto { public string MessageID { get; set; } = string.Empty; public string UserID { get; set; } = string.Empty; }
public sealed class TypingEventDto { public string UserID { get; set; } = string.Empty; public string ThreadID { get; set; } = string.Empty; }
public sealed class CatchUpMessagesDto { public BulkUpdateDto? Update { get; set; } public bool InitialSync { get; set; } }
public sealed class PostNotificationDto
{
    public string ID { get; set; } = string.Empty;
    public string Kind { get; set; } = string.Empty;
    public string OpenThread { get; set; } = string.Empty;
    public string? Icon { get; set; } // base64 from Go encoding/json []byte
    public string AuthorID { get; set; } = string.Empty;
    public string AuthorName { get; set; } = string.Empty;
    public string GroupName { get; set; } = string.Empty;
    public string Text { get; set; } = string.Empty;
    public int ImageCount { get; set; }
    public int FileCount { get; set; }
}
public sealed class ActionResultDto
{
    public string ActionID { get; set; } = string.Empty;
    public bool OK { get; set; }
    public string ErrorCode { get; set; } = string.Empty;
    public string Error { get; set; } = string.Empty;
}
public sealed class SetSecurityStatusDto { public SecurityStatusDto? Status { get; set; } }
public sealed class RecoveryCodeCreatedDto { public string ActionID { get; set; } = string.Empty; public string Code { get; set; } = string.Empty; }
public sealed class ActionValueDto { public string ActionID { get; set; } = string.Empty; public string Value { get; set; } = string.Empty; }
public sealed class DMHistoryDto { public string UserID { get; set; } = string.Empty; public InitialStateDto? History { get; set; } }
public sealed class ThreadHistoryPageDto
{
    public string Thread { get; set; } = string.Empty;
    public bool IsGroup { get; set; }
    public bool HasMore { get; set; }
    public HistoryCursorDto? NextCursor { get; set; }
    public InitialStateDto? History { get; set; }
}

public sealed record AttachmentSendInput(string Path, string Name, bool CopyIn = false);

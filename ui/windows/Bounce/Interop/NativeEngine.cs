using Bounce.Models;
using System.Collections.Concurrent;
using System.Runtime.CompilerServices;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;

namespace Bounce.Interop;

public sealed record EngineEventPacket(string EventType, string PayloadJson);

public sealed record DecodedImage(byte[] Bgra, int Width, int Height, int OriginalWidth, int OriginalHeight);

public sealed record OpenStatus(bool Ok, string ErrorCode, string ErrorMessage);

public static unsafe partial class NativeEngine
{
    private const string DllName = "bounce_engine.dll";
    public const int ExpectedBindingVersion = 1;

    public const int FileStatusDownloaded = 1 << 0;
    public const int FileStatusEmbedded = 1 << 1;
    public const int FileStatusWanted = 1 << 2;

    private static readonly ConcurrentQueue<EngineEventPacket> EventQueue = new();
    private static Action? _onEventsQueued;

    // --- Raw P/Invoke imports ---

    [LibraryImport(DllName)]
    internal static partial int bounce_binding_version();

    [LibraryImport(DllName)]
    internal static partial void bounce_free(nint ptr);

    [LibraryImport(DllName)]
    internal static partial nint bounce_config_directory();

    [LibraryImport(DllName)]
    internal static partial nint bounce_new_id();

    [LibraryImport(DllName)]
    internal static partial void bounce_start_encrypted();

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_open(string password, delegate* unmanaged[Cdecl]<byte*, byte*, int, void> cb);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_recover(string recoveryCode, string newPassword);

    [LibraryImport(DllName)]
    internal static partial nint bounce_reset();

    [LibraryImport(DllName)]
    internal static partial void bounce_shutdown();

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_command(string cmd, string argsJson);

    [LibraryImport(DllName)]
    internal static partial nint bounce_version_string();

    [LibraryImport(DllName)]
    internal static partial nint bounce_current_user_id();

    [LibraryImport(DllName)]
    internal static partial int bounce_network_online();

    [LibraryImport(DllName)]
    internal static partial int bounce_cancel_sync_request();

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_set_profile(string profileName, string deviceName, byte* imgPtr, int imgLen, string actionId);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_update_profile_image(byte* imgPtr, int imgLen, string actionId);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_set_group_image(string groupId, byte* imgPtr, int imgLen, string actionId);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_create_group(string argsJson, byte* imgPtr, int imgLen, string actionId);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_set_notification_icon(string threadId, byte* iconPtr, int iconLen);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial int bounce_file_status(string fileId);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_get_file_data(string fileId, out int outLen, out nint outErr);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_get_file_path(string fileId, out nint outErr);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial ulong bounce_file_open(string fileId, out long outSize, out nint outErr);

    [LibraryImport(DllName)]
    internal static partial int bounce_file_read_at(ulong handle, long offset, byte* buf, int bufLen);

    [LibraryImport(DllName)]
    internal static partial void bounce_file_close(ulong handle);

    [LibraryImport(DllName)]
    internal static partial nint bounce_decode_image_bgra(
        byte* dataPtr, int dataLen, int maxDim,
        out int outW, out int outH, out int outOrigW, out int outOrigH, out int outLen, out nint outErr);

    [LibraryImport(DllName)]
    internal static partial nint bounce_detect_image_ext(byte* dataPtr, int dataLen);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_decode_blurhash_bgra(
        string hash, int reqW, int reqH, out int outW, out int outH, out int outLen);

    [LibraryImport(DllName, StringMarshalling = StringMarshalling.Utf8)]
    internal static partial nint bounce_encode_qr_png(string text, int size, out int outLen);

    [LibraryImport(DllName)]
    internal static partial nint bounce_decode_qr_bgra(byte* bgraPtr, int w, int h);

    // --- Event callback trampoline ---

    [UnmanagedCallersOnly(CallConvs = [typeof(CallConvCdecl)])]
    private static void OnNativeEvent(byte* eventTypePtr, byte* payloadPtr, int payloadLen)
    {
        try
        {
            string eventType = Marshal.PtrToStringUTF8((nint)eventTypePtr) ?? string.Empty;
            string payload = (payloadPtr != null && payloadLen > 0)
                ? Encoding.UTF8.GetString(new ReadOnlySpan<byte>(payloadPtr, payloadLen))
                : "{}";
            EventQueue.Enqueue(new EngineEventPacket(eventType, payload));
            Volatile.Read(ref _onEventsQueued)?.Invoke();
        }
        catch
        {
            // Never let managed exceptions cross back into Go/C.
        }
    }

    public static void SetEventNotifier(Action? onEventsQueued) => Volatile.Write(ref _onEventsQueued, onEventsQueued);

    public static bool TryDequeueEvent(out EngineEventPacket? packet) => EventQueue.TryDequeue(out packet);

    // --- Memory helpers ---

    internal static string TakeUtf8String(nint ptr)
    {
        if (ptr == 0) return string.Empty;
        try
        {
            return Marshal.PtrToStringUTF8(ptr) ?? string.Empty;
        }
        finally
        {
            bounce_free(ptr);
        }
    }

    private static byte[]? TakeBytes(nint ptr, int len)
    {
        if (ptr == 0 || len <= 0)
        {
            if (ptr != 0) bounce_free(ptr);
            return null;
        }
        try
        {
            byte[] copy = new byte[len];
            Marshal.Copy(ptr, copy, 0, len);
            return copy;
        }
        finally
        {
            bounce_free(ptr);
        }
    }

    private static OpenStatus ParseStatus(nint ptr)
    {
        string raw = TakeUtf8String(ptr);
        if (string.IsNullOrEmpty(raw))
        {
            return new OpenStatus(true, string.Empty, string.Empty);
        }
        try
        {
            var dto = JsonSerializer.Deserialize<StatusErrorDto>(raw, EngineConstants.JsonOptions);
            return new OpenStatus(false, dto?.Code ?? string.Empty, dto?.Error ?? raw);
        }
        catch
        {
            return new OpenStatus(false, string.Empty, raw);
        }
    }

    // --- Lifecycle ---

    public static void VerifyBindingVersion()
    {
        int actual = bounce_binding_version();
        if (actual != ExpectedBindingVersion)
        {
            throw new InvalidOperationException(
                $"bounce_engine.dll binding version mismatch: expected {ExpectedBindingVersion}, got {actual}");
        }
    }

    public static string GetConfigDirectory() => TakeUtf8String(bounce_config_directory());
    public static string NewId() => TakeUtf8String(bounce_new_id());
    public static string VersionString() => TakeUtf8String(bounce_version_string());
    public static string CurrentUserId() => TakeUtf8String(bounce_current_user_id());
    public static bool NetworkOnline() => bounce_network_online() != 0;
    public static bool CancelSyncRequest() => bounce_cancel_sync_request() != 0;

    public static OpenStatus Open(string password) => ParseStatus(bounce_open(password ?? string.Empty, &OnNativeEvent));
    public static OpenStatus Recover(string recoveryCode, string newPassword) => ParseStatus(bounce_recover(recoveryCode, newPassword ?? string.Empty));
    public static OpenStatus Reset() => ParseStatus(bounce_reset());
    public static void Shutdown() => bounce_shutdown();

    // --- Typed command helpers ---

    public static string Command(string cmd, object? args = null)
    {
        string json = args is null ? "{}" : JsonSerializer.Serialize(args, EngineConstants.JsonOptions);
        return TakeUtf8String(bounce_command(cmd, json));
    }

    public static string SetProfile(string profileName, byte[]? image, string deviceName, string actionId)
    {
        fixed (byte* p = image)
        {
            return TakeUtf8String(bounce_set_profile(profileName, deviceName, p, image?.Length ?? 0, actionId));
        }
    }

    public static string UpdateProfileImage(byte[]? image, string actionId)
    {
        fixed (byte* p = image)
        {
            return TakeUtf8String(bounce_update_profile_image(p, image?.Length ?? 0, actionId));
        }
    }

    public static string SetGroupImage(string groupId, byte[]? image, string actionId)
    {
        fixed (byte* p = image)
        {
            return TakeUtf8String(bounce_set_group_image(groupId, p, image?.Length ?? 0, actionId));
        }
    }

    public static string CreateGroup(
        string name,
        IReadOnlyList<string> initialInvites,
        long retention,
        bool restrictUserManagement,
        bool restrictGroupEdits,
        bool restrictPosting,
        byte[]? image,
        string actionId)
    {
        string json = JsonSerializer.Serialize(new
        {
            name,
            initialInvites,
            retention,
            restrictUserManagement,
            restrictGroupEdits,
            restrictPosting,
        }, EngineConstants.JsonOptions);
        fixed (byte* p = image)
        {
            return TakeUtf8String(bounce_create_group(json, p, image?.Length ?? 0, actionId));
        }
    }

    public static void SetNotificationIcon(string threadId, byte[]? pngBytes)
    {
        fixed (byte* p = pngBytes)
        {
            _ = TakeUtf8String(bounce_set_notification_icon(threadId, p, pngBytes?.Length ?? 0));
        }
    }

    // --- File queries & streaming ---

    public static int GetFileStatus(string fileId) => bounce_file_status(fileId);
    public static bool FileDownloaded(string fileId) { int s = bounce_file_status(fileId); return s >= 0 && (s & FileStatusDownloaded) != 0; }
    public static bool FileEmbedded(string fileId) { int s = bounce_file_status(fileId); return s >= 0 && (s & FileStatusEmbedded) != 0; }
    public static bool FileWanted(string fileId) { int s = bounce_file_status(fileId); return s >= 0 && (s & FileStatusWanted) != 0; }

    public static (byte[]? Data, string Error) GetFileData(string fileId)
    {
        nint ptr = bounce_get_file_data(fileId, out int len, out nint errPtr);
        string err = TakeUtf8String(errPtr);
        byte[]? data = TakeBytes(ptr, len);
        return (data, err);
    }

    public static (string Path, string Error) GetFilePath(string fileId)
    {
        nint ptr = bounce_get_file_path(fileId, out nint errPtr);
        string err = TakeUtf8String(errPtr);
        string path = TakeUtf8String(ptr);
        return (path, err);
    }

    public static (ulong Handle, long Size, string Error) OpenFileHandle(string fileId)
    {
        ulong h = bounce_file_open(fileId, out long size, out nint errPtr);
        string err = TakeUtf8String(errPtr);
        return (h, size, err);
    }

    public static int ReadFileAt(ulong handle, long offset, Span<byte> destination)
    {
        if (destination.IsEmpty) return 0;
        fixed (byte* p = destination)
        {
            return bounce_file_read_at(handle, offset, p, destination.Length);
        }
    }

    public static void CloseFileHandle(ulong handle)
    {
        if (handle != 0) bounce_file_close(handle);
    }

    // --- Media, BlurHash & QR helpers ---

    public static (DecodedImage? Image, string Error) DecodeImageBgra(byte[] data, int maxDim = 0)
    {
        if (data.Length == 0) return (null, "empty image");
        fixed (byte* p = data)
        {
            nint ptr = bounce_decode_image_bgra(
                p, data.Length, maxDim,
                out int w, out int h, out int ow, out int oh, out int len, out nint errPtr);
            string err = TakeUtf8String(errPtr);
            byte[]? bgra = TakeBytes(ptr, len);
            if (!string.IsNullOrEmpty(err) || bgra is null || w <= 0 || h <= 0)
            {
                return (null, string.IsNullOrEmpty(err) ? "decode failed" : err);
            }
            return (new DecodedImage(bgra, w, h, ow, oh), string.Empty);
        }
    }

    public static string DetectImageExt(byte[] data)
    {
        if (data.Length == 0) return ".png";
        fixed (byte* p = data)
        {
            return TakeUtf8String(bounce_detect_image_ext(p, data.Length));
        }
    }

    public static DecodedImage? DecodeBlurHashBgra(string hash, int width = 32, int height = 32)
    {
        if (string.IsNullOrEmpty(hash)) return null;
        nint ptr = bounce_decode_blurhash_bgra(hash, width, height, out int w, out int h, out int len);
        byte[]? bgra = TakeBytes(ptr, len);
        if (bgra is null || w <= 0 || h <= 0) return null;
        return new DecodedImage(bgra, w, h, w, h);
    }

    public static byte[]? EncodeQrPng(string text, int size = 256)
    {
        if (string.IsNullOrEmpty(text)) return null;
        nint ptr = bounce_encode_qr_png(text, size, out int len);
        return TakeBytes(ptr, len);
    }

    public static string? DecodeQrBgra(ReadOnlySpan<byte> bgra, int width, int height)
    {
        if (width <= 0 || height <= 0 || bgra.Length < width * height * 4) return null;
        fixed (byte* p = bgra)
        {
            string res = TakeUtf8String(bounce_decode_qr_bgra(p, width, height));
            return string.IsNullOrEmpty(res) ? null : res;
        }
    }
}

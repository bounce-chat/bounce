using Bounce.Interop;
using System.Runtime.InteropServices.WindowsRuntime;
using Windows.Foundation;
using Windows.Storage.Streams;

namespace Bounce.Services;

/// <summary>
/// Read-only WinRT IRandomAccessStream backed directly by chat.Engine.OpenFile
/// (decrypting 1 MiB blob chunks on demand in memory with zero plaintext temp files).
/// </summary>
public sealed class BounceBlobStream : IRandomAccessStream
{
    private ulong _handle;
    private readonly long _size;
    private ulong _position;
    private bool _disposed;

    private BounceBlobStream(ulong handle, long size)
    {
        _handle = handle;
        _size = size;
    }

    public static (BounceBlobStream? Stream, string Error) Open(string fileId)
    {
        var (handle, size, err) = NativeEngine.OpenFileHandle(fileId);
        if (!string.IsNullOrEmpty(err) || handle == 0)
        {
            return (null, string.IsNullOrEmpty(err) ? "failed to open blob" : err);
        }
        return (new BounceBlobStream(handle, size), string.Empty);
    }

    public bool CanRead => !_disposed;
    public bool CanWrite => false;
    public ulong Position => _position;
    public ulong Size
    {
        get => (ulong)Math.Max(0, _size);
        set => throw new NotSupportedException();
    }

    public void Seek(ulong position) => _position = position;

    public IInputStream GetInputStreamAt(ulong position) => new OffsetInputStream(this, position);
    public IOutputStream GetOutputStreamAt(ulong position) => throw new NotSupportedException();
    public IRandomAccessStream CloneStream() => throw new NotSupportedException();

    public IAsyncOperationWithProgress<IBuffer, uint> ReadAsync(IBuffer buffer, uint count, InputStreamOptions options)
    {
        return AsyncInfo.Run<IBuffer, uint>((ct, progress) => Task.Run(() =>
        {
            uint read = ReadInternal(_position, buffer, count);
            _position += read;
            progress.Report(read);
            return buffer;
        }, ct));
    }

    internal uint ReadInternal(ulong offset, IBuffer buffer, uint count)
    {
        if (_disposed || _handle == 0 || count == 0 || offset >= (ulong)_size)
        {
            buffer.Length = 0;
            return 0;
        }
        int toRead = (int)Math.Min(count, Math.Min(buffer.Capacity, (ulong)_size - offset));
        byte[] tmp = new byte[toRead];
        int n = NativeEngine.ReadFileAt(_handle, (long)offset, tmp.AsSpan(0, toRead));
        if (n <= 0)
        {
            buffer.Length = 0;
            return 0;
        }
        using var dst = buffer.AsStream();
        dst.Write(tmp, 0, n);
        buffer.Length = (uint)n;
        return (uint)n;
    }

    public IAsyncOperationWithProgress<uint, uint> WriteAsync(IBuffer buffer) => throw new NotSupportedException();
    public IAsyncOperation<bool> FlushAsync() => Task.FromResult(true).AsAsyncOperation();

    public void Dispose()
    {
        if (_disposed) return;
        _disposed = true;
        ulong h = Interlocked.Exchange(ref _handle, 0);
        if (h != 0) NativeEngine.CloseFileHandle(h);
    }

    private sealed class OffsetInputStream(BounceBlobStream parent, ulong startPos) : IInputStream
    {
        private ulong _pos = startPos;

        public IAsyncOperationWithProgress<IBuffer, uint> ReadAsync(IBuffer buffer, uint count, InputStreamOptions options)
        {
            return AsyncInfo.Run<IBuffer, uint>((ct, progress) => Task.Run(() =>
            {
                uint n = parent.ReadInternal(_pos, buffer, count);
                _pos += n;
                progress.Report(n);
                return buffer;
            }, ct));
        }

        public void Dispose() { }
    }

    public static string MimeTypeForFilename(string? fileName)
    {
        string ext = Path.GetExtension(fileName ?? string.Empty).ToLowerInvariant();
        return ext switch
        {
            ".mp4" or ".m4v" => "video/mp4",
            ".mov" => "video/quicktime",
            ".webm" => "video/webm",
            ".mkv" => "video/x-matroska",
            ".avi" => "video/x-msvideo",
            ".ogv" => "video/ogg",
            _ => "video/mp4",
        };
    }

    /// <summary>
    /// Streams decrypted blob chunks to a user-selected destination path (Save video / Save attachment).
    /// </summary>
    public static async Task<string> CopyBlobToDestinationAsync(string fileId, string destinationPath)
    {
        return await Task.Run(() =>
        {
            var (handle, size, err) = NativeEngine.OpenFileHandle(fileId);
            if (!string.IsNullOrEmpty(err) || handle == 0)
            {
                return string.IsNullOrEmpty(err) ? "unable to open file" : err;
            }
            try
            {
                using var fs = new FileStream(destinationPath, FileMode.Create, FileAccess.Write, FileShare.None, 256 * 1024);
                byte[] buf = new byte[256 * 1024];
                long offset = 0;
                while (offset < size)
                {
                    int n = NativeEngine.ReadFileAt(handle, offset, buf);
                    if (n <= 0) break;
                    fs.Write(buf, 0, n);
                    offset += n;
                }
                return string.Empty;
            }
            catch (Exception ex)
            {
                return ex.Message;
            }
            finally
            {
                NativeEngine.CloseFileHandle(handle);
            }
        });
    }
}

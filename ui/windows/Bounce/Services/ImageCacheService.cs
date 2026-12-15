using Bounce.Interop;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml.Media.Imaging;
using System.Runtime.InteropServices.WindowsRuntime;

namespace Bounce.Services;

public sealed class ImageCacheService
{
    private const int MaxCacheEntries = 256;
    private readonly DispatcherQueue _dispatcher;
    private readonly Dictionary<string, (WriteableBitmap Bitmap, int OrigW, int OrigH)> _cache = new(StringComparer.OrdinalIgnoreCase);
    private readonly LinkedList<string> _lru = new();
    private readonly HashSet<string> _inFlight = new(StringComparer.OrdinalIgnoreCase);

    public event Action<string>? ImageReady;

    public ImageCacheService(DispatcherQueue dispatcher)
    {
        _dispatcher = dispatcher;
    }

    public bool TryGetCached(string key, out WriteableBitmap? bitmap, out int origW, out int origH)
    {
        if (_cache.TryGetValue(key, out var entry))
        {
            bitmap = entry.Bitmap;
            origW = entry.OrigW;
            origH = entry.OrigH;
            return true;
        }
        bitmap = null;
        origW = 0;
        origH = 0;
        return false;
    }

    public void InvalidateFile(string fileId)
    {
        var toRemove = _cache.Keys.Where(k => k.StartsWith($"file:{fileId}:", StringComparison.OrdinalIgnoreCase)).ToList();
        foreach (string k in toRemove)
        {
            _cache.Remove(k);
            _lru.Remove(k);
        }
    }

    public void Clear()
    {
        _cache.Clear();
        _lru.Clear();
        _inFlight.Clear();
    }

    public WriteableBitmap? GetOrRequestFileImage(string fileId, int maxDim)
    {
        if (string.IsNullOrEmpty(fileId)) return null;
        string key = $"file:{fileId}:{maxDim}";
        if (_cache.TryGetValue(key, out var cached)) return cached.Bitmap;
        if (!_inFlight.Add(key)) return null;

        _ = Task.Run(() =>
        {
            var (data, err) = NativeEngine.GetFileData(fileId);
            if (!string.IsNullOrEmpty(err) || data is null || data.Length == 0)
            {
                _dispatcher.TryEnqueue(() => _inFlight.Remove(key));
                return;
            }
            var (decoded, decErr) = NativeEngine.DecodeImageBgra(data, maxDim);
            _dispatcher.TryEnqueue(() =>
            {
                _inFlight.Remove(key);
                if (!string.IsNullOrEmpty(decErr) || decoded is null) return;
                var bmp = CreateBitmap(decoded);
                PutCache(key, bmp, decoded.OriginalWidth, decoded.OriginalHeight);
                ImageReady?.Invoke(fileId);
            });
        });
        return null;
    }

    public WriteableBitmap? GetOrCreateBlurHash(string? hash, int w = 32, int h = 32)
    {
        if (string.IsNullOrEmpty(hash)) return null;
        string key = $"bh:{hash}:{w}x{h}";
        if (_cache.TryGetValue(key, out var cached)) return cached.Bitmap;
        var decoded = NativeEngine.DecodeBlurHashBgra(hash, w, h);
        if (decoded is null) return null;
        var bmp = CreateBitmap(decoded);
        PutCache(key, bmp, decoded.Width, decoded.Height);
        return bmp;
    }

    public static WriteableBitmap? DecodeRawBytesToBitmap(byte[] bytes, int maxDim = 0)
    {
        var (decoded, err) = NativeEngine.DecodeImageBgra(bytes, maxDim);
        if (!string.IsNullOrEmpty(err) || decoded is null) return null;
        return CreateBitmap(decoded);
    }

    public static WriteableBitmap? CreateQrBitmap(string text, int size = 256)
    {
        byte[]? png = NativeEngine.EncodeQrPng(text, size);
        if (png is null) return null;
        return DecodeRawBytesToBitmap(png, 0);
    }

    public static WriteableBitmap CreateBitmap(DecodedImage decoded)
    {
        var bmp = new WriteableBitmap(decoded.Width, decoded.Height);
        using Stream stream = bmp.PixelBuffer.AsStream();
        stream.Write(decoded.Bgra, 0, decoded.Bgra.Length);
        bmp.Invalidate();
        return bmp;
    }

    private void PutCache(string key, WriteableBitmap bmp, int ow, int oh)
    {
        if (_cache.ContainsKey(key))
        {
            _lru.Remove(key);
        }
        _cache[key] = (bmp, ow, oh);
        _lru.AddLast(key);
        while (_lru.Count > MaxCacheEntries && _lru.First is not null)
        {
            string oldest = _lru.First.Value;
            _lru.RemoveFirst();
            _cache.Remove(oldest);
        }
    }
}

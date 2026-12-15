using System.Globalization;
using System.Text;

namespace Bounce.Util;

/// <summary>
/// Canonical cross-client per-ID HSV color matching ui/fyneui/default_image.go,
/// ui/android/ uuidColor, and ui/gtk/media.go (avatarColorRGB).
/// </summary>
public static class AvatarColor
{
    public static (byte R, byte G, byte B) FromId(string? hexId)
    {
        Span<byte> bytes = stackalloc byte[4];
        if (!string.IsNullOrEmpty(hexId) && hexId.Length >= 8)
        {
            for (int i = 0; i < 4; i++)
            {
                if (byte.TryParse(hexId.AsSpan(i * 2, 2), NumberStyles.HexNumber, CultureInfo.InvariantCulture, out byte b))
                {
                    bytes[i] = b;
                }
            }
        }
        return FromBytes(bytes);
    }

    public static (byte R, byte G, byte B) FromBytes(ReadOnlySpan<byte> id)
    {
        ushort firstTwo = id.Length >= 2 ? (ushort)((id[0] << 8) | id[1]) : (ushort)0;
        byte fourth = id.Length >= 4 ? id[3] : (byte)0;

        double h = firstTwo % 360;
        double s = (fourth % 10 + 65) / 100.0;
        const double v = 0.8;

        double c = v * s;
        double x = c * (1.0 - Math.Abs((h / 60.0) % 2.0 - 1.0));
        double m = v - c;

        double rPrime = 0, gPrime = 0, bPrime = 0;
        if (h < 60) { rPrime = c; gPrime = x; }
        else if (h < 120) { rPrime = x; gPrime = c; }
        else if (h < 180) { gPrime = c; bPrime = x; }
        else if (h < 240) { gPrime = x; bPrime = c; }
        else if (h < 300) { rPrime = x; bPrime = c; }
        else { rPrime = c; bPrime = x; }

        return (
            (byte)((rPrime + m) * 255.0),
            (byte)((gPrime + m) * 255.0),
            (byte)((bPrime + m) * 255.0));
    }

    public static string Initial(string? name)
    {
        if (string.IsNullOrWhiteSpace(name)) return "?";
        string trimmed = name.Trim();
        var enumerator = StringInfo.GetTextElementEnumerator(trimmed);
        if (enumerator.MoveNext())
        {
            string elem = enumerator.GetTextElement();
            if (!string.IsNullOrEmpty(elem))
            {
                return elem.ToUpperInvariant();
            }
        }
        return "?";
    }
}

using System.Text.Json;

namespace Bounce.State;

public sealed class UiPrefs
{
    public string Theme { get; set; } = "system"; // "system" | "light" | "dark"
    public string Locale { get; set; } = "en";
    public bool SystemTray { get; set; } = false;
    public bool GroupHistoryWarningDismissed { get; set; } = false;
    public bool RecoveryBannerDismissed { get; set; } = false;
    public int WindowWidth { get; set; } = 1120;
    public int WindowHeight { get; set; } = 740;
}

public static class PrefsStore
{
    private static readonly JsonSerializerOptions Options = new() { WriteIndented = true };

    public static string GetPath(string configDir) => Path.Combine(configDir, "ui_prefs.json");

    public static UiPrefs Load(string configDir)
    {
        try
        {
            string path = GetPath(configDir);
            if (!File.Exists(path)) return new UiPrefs();
            string raw = File.ReadAllText(path);
            return JsonSerializer.Deserialize<UiPrefs>(raw, Options) ?? new UiPrefs();
        }
        catch
        {
            return new UiPrefs();
        }
    }

    public static void Save(string configDir, UiPrefs prefs)
    {
        try
        {
            Directory.CreateDirectory(configDir);
            string path = GetPath(configDir);
            string tmp = path + ".tmp";
            File.WriteAllText(tmp, JsonSerializer.Serialize(prefs, Options));
            File.Move(tmp, path, overwrite: true);
        }
        catch
        {
            // Non-fatal UI preference write failure.
        }
    }
}

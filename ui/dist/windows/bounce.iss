; Inno Setup 6 installer script for Bounce (Windows desktop — WinUI 3).
; Invoked by .\make.ps1 release with:
;   /DMyAppVersion=<ver>
;   /DPublishDir=<abs path to self-contained publish folder>
;   /DOutputDir=<abs path to releases folder>
;   /DOutputBaseFilename=Bounce-<ver>-win-<arch>-setup
;   /DSourceRepo=<abs path to repo root>
;   /DArchAllowed=x64compatible|arm64

#ifndef MyAppVersion
  #error MyAppVersion must be defined via /DMyAppVersion=...
#endif
#ifndef PublishDir
  #error PublishDir must be defined via /DPublishDir=...
#endif
#ifndef OutputDir
  #error OutputDir must be defined via /DOutputDir=...
#endif
#ifndef OutputBaseFilename
  #define OutputBaseFilename "Bounce-" + MyAppVersion + "-setup"
#endif
#ifndef SourceRepo
  #define SourceRepo "../../.."
#endif
#ifndef ArchAllowed
  #define ArchAllowed "x64compatible"
#endif

[Setup]
; Stable GUID: never change across releases so newer installers upgrade cleanly in place.
AppId={{7E4B6C9A-3D21-4F8B-9C14-2A8E5F0B1D73}
AppName=Bounce
AppVersion={#MyAppVersion}
AppVerName=Bounce {#MyAppVersion}
AppPublisher=Bounce
AppPublisherURL=https://bounce.chat
AppSupportURL=https://bounce.chat
AppUpdatesURL=https://bounce.chat

; Per-user install by default (%LocalAppData%\Programs\Bounce, zero UAC prompt);
; admins can override to all-users via /ALLUSERS or the install-mode dialog.
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
DefaultDirName={autopf}\Bounce
DefaultGroupName=Bounce
DisableProgramGroupPage=yes

ArchitecturesAllowed={#ArchAllowed}
ArchitecturesInstallIn64BitMode={#ArchAllowed}

; Clean in-place upgrades: detect running Bounce.exe / bounce_engine.dll, close cleanly, and relaunch.
; User data lives in %AppData%\bounce and is never touched by install, upgrade, or uninstall.
CloseApplications=yes
CloseApplicationsFilter=*.exe,*.dll
RestartApplications=yes

SetupIconFile={#SourceRepo}\ui\windows\Bounce\Assets\bounce.ico
UninstallDisplayIcon={app}\Bounce.exe
UninstallDisplayName=Bounce
LicenseFile={#SourceRepo}\LICENSE

OutputDir={#OutputDir}
OutputBaseFilename={#OutputBaseFilename}
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked

[Files]
Source: "{#PublishDir}\*"; DestDir: "{app}"; Excludes: "*.pdb"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{autoprograms}\Bounce"; Filename: "{app}\Bounce.exe"
Name: "{autodesktop}\Bounce"; Filename: "{app}\Bounce.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\Bounce.exe"; Description: "{cm:LaunchProgram,Bounce}"; Flags: nowait postinstall skipifsilent

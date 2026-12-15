using Bounce.I18n;
using Bounce.Models;
using Bounce.State;
using Bounce.Util;
using Microsoft.VisualStudio.TestTools.UnitTesting;
using System.Text.Json;

namespace Bounce.Tests;

[TestClass]
public sealed class CoreLogicTests
{
    [TestInitialize]
    public void Init() => Strings.SetLocale("en");

    [TestMethod]
    public void Strings_Plurals_Rtl_And_SinglePass()
    {
        Assert.AreEqual("Bounce", Strings.AppName());
        Assert.AreEqual("Draft: ", Strings.ThreadDraftPrefix());
        Assert.AreEqual("1 member", Strings.ConvMemberCount(1));
        Assert.AreEqual("5 members", Strings.ConvMemberCount(5));
        // Single-pass substitution must not expand {target} inside actor name.
        Assert.AreEqual("{target} invited Bob", Strings.ConvSysUserInvited("{target}", "Bob"));

        Assert.IsTrue(Strings.IsRtl("ar"));
        Assert.IsTrue(Strings.IsRtl("fa"));
        Assert.IsTrue(Strings.IsRtl("he"));
        Assert.IsFalse(Strings.IsRtl("en"));

        Assert.AreEqual(PluralCategory.Zero, Strings.PluralCategoryFor("ar", 0));
        Assert.AreEqual(PluralCategory.Two, Strings.PluralCategoryFor("ar", 2));
        Assert.AreEqual(PluralCategory.Few, Strings.PluralCategoryFor("ru", 3));
        Assert.AreEqual(PluralCategory.Many, Strings.PluralCategoryFor("ru", 11));
        Assert.AreEqual(PluralCategory.Many, Strings.PluralCategoryFor("ga", 8));
        Assert.AreEqual(PluralCategory.Other, Strings.PluralCategoryFor("ja", 1));

        Assert.IsTrue(Strings.SetLocale("ar"));
        Assert.IsTrue(Strings.IsRtl());
        Assert.IsFalse(Strings.SetLocale("zz-ZZ"));
        Assert.AreEqual("en", Strings.CurrentLocale);
    }

    [TestMethod]
    public void AvatarColor_MatchesCanonicalCrossClientFormula()
    {
        // NilID => H=0, S=0.65, V=0.8 => c=0.52, m=0.28 => R=204, G=71, B=71
        var (r, g, b) = AvatarColor.FromId(EngineConstants.NilId);
        Assert.AreEqual((byte)204, r);
        Assert.AreEqual((byte)71, g);
        Assert.AreEqual((byte)71, b);
        Assert.AreEqual("A", AvatarColor.Initial("  alice"));
        Assert.AreEqual("?", AvatarColor.Initial("   "));
    }

    [TestMethod]
    public void Linkifier_EnforcesHttpHttpsAndBalancedParens()
    {
        var segs = Linkifier.Parse("See (https://en.wikipedia.org/wiki/Rust_(programming_language)).");
        var link = segs.FirstOrDefault(s => s.Href is not null);
        Assert.IsNotNull(link);
        Assert.AreEqual("https://en.wikipedia.org/wiki/Rust_(programming_language)", link.Href);

        var bare = Linkifier.Parse("Visit bounce.chat/docs and not archive.zip or clip.mov or bob@example.com");
        var links = bare.Where(s => s.Href is not null).ToList();
        Assert.AreEqual(1, links.Count);
        Assert.AreEqual("https://bounce.chat/docs", links[0].Href);

        Assert.IsFalse(Linkifier.IsAllowedExternalUrl("javascript:alert(1)"));
        Assert.IsFalse(Linkifier.IsAllowedExternalUrl("file:///C:/Windows/win.ini"));
        Assert.IsTrue(Linkifier.IsAllowedExternalUrl("http://localhost:8080/test"));
    }

    [TestMethod]
    public void AppStore_WindowedPaging_UnloadedUnread_HideChat_And_BackStack()
    {
        var store = new AppStore();
        const string selfId = "1111111111111111111111111111111111111111111111111111111111111111";
        const string aliceId = "2222222222222222222222222222222222222222222222222222222222222222";
        const string hiddenId = "3333333333333333333333333333333333333333333333333333333333333333";

        var init = new InitialStateDto
        {
            NetworkOnline = true,
            SecurityStatus = new SecurityStatusDto { KeystoreUsed = true, RecoveryCodeCreatedAt = 0 },
            Profile = new UserDto { ID = selfId, Name = "Me", State = new DMStateDto { Open = true } },
            Users =
            [
                new UserDto { ID = selfId, Name = "Me", State = new DMStateDto { Open = true, LastActivity = 50 } },
                new UserDto { ID = aliceId, Name = "Alice", IntroductionTime = 100, State = new DMStateDto { Open = true } },
                new UserDto { ID = hiddenId, Name = "Hidden", IntroductionTime = 200, State = new DMStateDto { Open = false } },
            ],
            DirectMessages =
            [
                new MessageDto { ID = "m2", Author = aliceId, Thread = aliceId, WrittenAt = 2000, SavedAt = 2000, Text = "newest", Seen = false },
            ],
            ThreadStates =
            [
                new ThreadHistoryStateDto
                {
                    Thread = aliceId, IsGroup = false, UnreadCount = 5, HasMore = true,
                    NextCursor = new HistoryCursorDto { Timestamp = 2000, SavedAt = 2000, ID = "m2" },
                },
            ],
        };

        store.ApplyEvent("InitialState", JsonSerializer.Serialize(init));
        Assert.IsTrue(store.ShouldShowRecoveryBanner(false));

        // Hidden DM must not appear in thread list even if it exists in Users.
        var rows = store.GetThreadList("", DateTimeOffset.UtcNow);
        Assert.AreEqual(2, rows.Count);
        var aliceRow = rows.Single(r => r.Key.Id == aliceId);
        Assert.AreEqual(5, aliceRow.UnreadCount);

        // Page in 2 older unread messages -> unloadedUnread drops from 4 to 2, total stays 5.
        var page1 = new ThreadHistoryPageDto
        {
            Thread = aliceId,
            IsGroup = false,
            HasMore = true,
            NextCursor = new HistoryCursorDto { Timestamp = 1000, SavedAt = 1000, ID = "m0" },
            History = new InitialStateDto
            {
                DirectMessages =
                [
                    new MessageDto { ID = "m1", Author = aliceId, Thread = aliceId, WrittenAt = 1500, SavedAt = 1500, Text = "older", Seen = false },
                ],
            },
        };
        store.ApplyEvent("ThreadHistoryPage", JsonSerializer.Serialize(page1));
        Assert.AreEqual(5, store.GetThreadList("", DateTimeOffset.UtcNow).Single(r => r.Key.Id == aliceId).UnreadCount);
        Assert.AreEqual(1, store.Timelines[new ThreadKey(ThreadKind.DirectMessage, aliceId)].LastPrependedCount);

        // Live message for hidden DM requests reopen; InitialSync CatchUp must NOT reopen it.
        var cuInitial = store.ApplyEvent("CatchUpMessages", JsonSerializer.Serialize(new CatchUpMessagesDto
        {
            InitialSync = true,
            Update = new BulkUpdateDto
            {
                DirectMessages = new() { [hiddenId] = [new MessageDto { ID = "h1", Author = hiddenId, Thread = hiddenId, WrittenAt = 3000, Text = "sync" }] },
            },
        }));
        Assert.AreEqual(0, cuInitial.ReopenDMUserIds.Count);

        var liveHidden = store.ApplyEvent("DisplayDirectMessage", JsonSerializer.Serialize(
            new MessageDto { ID = "h2", Author = hiddenId, Thread = hiddenId, WrittenAt = 3001, Text = "live" }));
        Assert.AreEqual(1, liveHidden.ReopenDMUserIds.Count);
        Assert.AreEqual(hiddenId, liveHidden.ReopenDMUserIds[0]);

        // Subview back-stack cycle unwinding + revocation pruning.
        store.PushSubview(new SubviewDestination(SubviewKind.Contacts));
        store.PushSubview(new SubviewDestination(SubviewKind.ContactProfile, aliceId));
        store.PushSubview(new SubviewDestination(SubviewKind.Contacts));
        Assert.AreEqual(SubviewKind.Contacts, store.ActiveSubview.Kind);
        Assert.AreEqual(SubviewKind.None, store.PopSubview().Kind);
    }

    [TestMethod]
    public void AppStore_MergedRuns_RespectFiveMinuteAndDayBoundaries()
    {
        var a = new TimelineItem { Kind = TimelineKind.Message, Author = "u1", Timestamp = 1_700_000_000 };
        var b = new TimelineItem { Kind = TimelineKind.Message, Author = "u1", Timestamp = 1_700_000_299 };
        var c = new TimelineItem { Kind = TimelineKind.Message, Author = "u1", Timestamp = 1_700_000_301 };
        var d = new TimelineItem { Kind = TimelineKind.System, Author = "u1", Timestamp = 1_700_000_050 };

        Assert.IsTrue(AppStore.CanMerge(a, b));
        Assert.IsFalse(AppStore.CanMerge(a, c));
        Assert.IsFalse(AppStore.CanMerge(a, d));
    }

    [TestMethod]
    public void GroupDto_IsPendingInvite_RequiresInvitedAtAndZeroAcceptedAt()
    {
        // Created/joined group with no invite timestamp is NOT a pending invite.
        var createdGroup = new GroupDto { ID = "g1", Name = "Created", CreatedAt = 100, InvitedAt = 0, AcceptedAt = 0 };
        Assert.IsFalse(createdGroup.IsPendingInvite);

        // Accepted invite is NOT a pending invite.
        var acceptedGroup = new GroupDto { ID = "g2", Name = "Joined", InvitedAt = 100, AcceptedAt = 200 };
        Assert.IsFalse(acceptedGroup.IsPendingInvite);

        // Unaccepted invite IS a pending invite.
        var pendingGroup = new GroupDto { ID = "g3", Name = "Invited", InvitedAt = 100, AcceptedAt = 0 };
        Assert.IsTrue(pendingGroup.IsPendingInvite);
    }

    [TestMethod]
    public void DateFormatting_FormatMessageTime_MatchesFyneDateBuckets()
    {
        var origCulture = System.Globalization.CultureInfo.CurrentCulture;
        try
        {
            System.Globalization.CultureInfo.CurrentCulture = System.Globalization.CultureInfo.GetCultureInfo("en-US");
            Strings.SetLocale("en");

            var localTz = TimeZoneInfo.Local;
            var nowDt = new DateTime(2026, 3, 10, 15, 4, 0, DateTimeKind.Unspecified);
            var now = new DateTimeOffset(nowDt, localTz.GetUtcOffset(nowDt));
            long At(TimeSpan delta)
            {
                var d = nowDt + delta;
                return new DateTimeOffset(d, localTz.GetUtcOffset(d)).ToUnixTimeSeconds();
            }

            Assert.AreEqual(Strings.TimeNow(), DateFormatting.FormatMessageTime(At(TimeSpan.FromSeconds(-30)), now));
            Assert.AreEqual("1:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromHours(-2)), now));
            Assert.AreEqual("Mon 4:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromHours(-23)), now));
            Assert.AreEqual("Wed 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(-6)), now));
            Assert.AreEqual("Mar 2, 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(-8)), now));
            Assert.AreEqual("Mar 10, 2025 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(-365)), now));
            Assert.AreEqual("Wed 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(1)), now));
            Assert.AreEqual("Mar 20, 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(10)), now));
            Assert.AreEqual("Jan 5, 2027 3:04 PM", DateFormatting.FormatMessageTime(At(TimeSpan.FromDays(301)), now));

            // SA2-04: extreme timestamps never throw.
            _ = DateFormatting.FormatMessageTime(long.MinValue, now);
            _ = DateFormatting.FormatMessageTime(long.MaxValue, now);
        }
        finally
        {
            System.Globalization.CultureInfo.CurrentCulture = origCulture;
        }
    }

    [TestMethod]
    public void AppStore_InitialSync_ActivatesImmediatelyOnAcceptedWithReferences()
    {
        var store = new AppStore();
        var accChanges = store.ApplyEvent("SyncDeviceRequestAccepted", JsonSerializer.Serialize(new SyncDeviceRequestAcceptedDto
        {
            User = new UserDto { ID = "u1", Name = "Me" },
            Devices = [new DeviceDto { ID = "d1", Local = true }],
            References = true,
        }));
        Assert.IsTrue(store.InitialSyncActive);
        Assert.IsFalse(store.InitialSyncPreparing);
        Assert.AreEqual(0, store.InitialSyncTotal);
        Assert.IsTrue(accChanges.SyncProgressChanged);
        Assert.IsTrue(accChanges.BannersChanged);

        store.ApplyEvent("InitialSyncPreparing", "{}");
        Assert.IsTrue(store.InitialSyncPreparing);

        store.ApplyEvent("InitialSyncProgress", JsonSerializer.Serialize(new InitialSyncProgressDto { Completed = 25, Total = 100 }));
        Assert.IsTrue(store.InitialSyncActive);
        Assert.IsFalse(store.InitialSyncPreparing);
        Assert.AreEqual(25, store.InitialSyncCompleted);
        Assert.AreEqual(100, store.InitialSyncTotal);

        store.ApplyEvent("InitialSyncComplete", "{}");
        Assert.IsFalse(store.InitialSyncActive);
        Assert.IsFalse(store.InitialSyncPreparing);
    }
}

package chat.bounce.ui

import android.net.Uri
import android.widget.Toast
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.DialogProperties
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.navigation.NavHostController
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.dialog
import androidx.navigation.navArgument
import chat.bounce.BounceApplication
import chat.bounce.R
import chat.bounce.data.ChatRepository
import chat.bounce.data.PendingShare
import chat.bounce.data.RepositoryEffect
import chat.bounce.engine.EngineHolder
import chat.bounce.ui.contacts.AddContactScreen
import chat.bounce.ui.contacts.ContactsScreen
import chat.bounce.ui.conversation.ConversationScreen
import chat.bounce.ui.details.ContactProfileScreen
import chat.bounce.ui.details.GroupInfoScreen
import chat.bounce.ui.devices.DevicesScreen
import chat.bounce.ui.groups.GroupInviteScreen
import chat.bounce.ui.groups.NewGroupScreen
import chat.bounce.ui.lock.LockedScreen
import chat.bounce.ui.onboarding.OnboardingScreen
import chat.bounce.ui.settings.SettingsScreen
import chat.bounce.ui.share.ShareTargetScreen
import chat.bounce.ui.threads.NewChatSheet
import chat.bounce.ui.threads.ThreadListScreen
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch

/**
 * Every destination in the app.
 *
 * The Fyne client kept a hand-rolled `viewStack` of int view types; here the
 * back stack is Navigation's, and the thread UUID that used to live in
 * `view.context` is a route argument.
 */
object Routes {
    const val ONBOARDING = "onboarding"
    const val THREADS = "threads"
    const val CONVERSATION = "conversation/{threadId}"
    const val NEW_CHAT = "newChat"
    const val NEW_GROUP = "newGroup"
    const val CONTACTS = "contacts"
    const val ADD_CONTACT = "addContact"
    const val DEVICES = "devices"
    const val SETTINGS = "settings"
    const val SHARE_TARGET = "shareTarget"

    // A thread's info screen is two destinations, not one: a group and a DM have
    // nothing in common beyond being reachable from the same toolbar button.
    const val GROUP_INFO = "groupInfo/{groupId}"
    const val GROUP_INVITE = "groupInvite/{groupId}"
    const val CONTACT_PROFILE = "contactProfile/{userId}"

    const val ARG_THREAD_ID = "threadId"
    const val ARG_GROUP_ID = "groupId"
    const val ARG_USER_ID = "userId"

    fun conversation(threadId: String): String = "conversation/${Uri.encode(threadId)}"

    fun groupInfo(groupId: String): String = "groupInfo/${Uri.encode(groupId)}"

    fun groupInvite(groupId: String): String = "groupInvite/${Uri.encode(groupId)}"

    fun contactProfile(userId: String): String = "contactProfile/${Uri.encode(userId)}"
}

private val REVOKED_UNAVAILABLE_ROUTES = setOf(
    Routes.ADD_CONTACT,
    Routes.DEVICES,
)

/**
 * @param deepLinkThreadId a thread UUID from a notification tap or a
 *   conversation shortcut, or null. Consumed via [onDeepLinkHandled] once
 *   navigated, so a configuration change does not re-open the thread.
 */
@Composable
fun BounceNavHost(
    navController: NavHostController,
    deepLinkThreadId: String?,
    onDeepLinkHandled: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val profile by ChatRepository.profile.collectAsStateWithLifecycle()
    val ready by rememberEngineReady(hasProfile = profile != null)

    // An install that needs its password, its recovery code or a decision from
    // the user is not open, and nothing below can be shown until it is.
    val lockReason by EngineHolder.lockReason.collectAsStateWithLifecycle()
    lockReason?.let { reason ->
        LockedScreen(reason = reason, modifier = modifier)
        return
    }

    // Before the engine has handed over its initial state, "no profile" and
    // "not read yet" look identical, and guessing wrong flashes the first-run
    // flow at an existing user on every cold start.
    if (!ready) {
        LoadingScreen(modifier)
        return
    }

    // A device that finishes pairing receives its profile over sync rather than
    // from the setup flow, so leaving onboarding cannot depend on onDone alone.
    // Wait for initialSync to finish before leaving onboarding so LinkProgress
    // stays visible while history imports.
    val context = LocalContext.current
    val initialSync by ChatRepository.initialSync.collectAsStateWithLifecycle()
    val deviceRevoked by ChatRepository.deviceRevoked.collectAsStateWithLifecycle()
    val currentEntry by navController.currentBackStackEntryAsState()
    val unmanageableDeviceIds by ChatRepository.unmanageableDevices.collectAsStateWithLifecycle()
    val devices by ChatRepository.devices.collectAsStateWithLifecycle()
    var noticeDialog by remember { mutableStateOf<Pair<String, String>?>(null) }

    LaunchedEffect(Unit) {
        ChatRepository.effects.collect { effect ->
            if (ChatRepository.initialSync.value.isRunning) return@collect
            when (effect) {
                is RepositoryEffect.UserAdded -> {
                    // AddContactScreen handles navigating straight to the DM
                    // when it is active; if the user navigated away, tell them.
                    if (navController.currentDestination?.route != Routes.ADD_CONTACT) {
                        val name = effect.displayName.ifBlank {
                            context.getString(R.string.conv_sys_someone)
                        }
                        Toast.makeText(
                            context,
                            context.getString(R.string.add_contact_added, name),
                            Toast.LENGTH_LONG,
                        ).show()
                    }
                }

                is RepositoryEffect.RemovedFromGroup -> {
                    val myId = ChatRepository.currentUserId
                    if (effect.actorId.isNotBlank() && effect.actorId != myId) {
                        val actor = effect.actorName.ifBlank {
                            context.getString(R.string.conv_sys_someone)
                        }
                        val group = effect.groupName.ifBlank {
                            context.getString(R.string.group_info_title)
                        }
                        val bodyRes = if (effect.wasInvite) {
                            R.string.group_invite_removed_body
                        } else {
                            R.string.group_removed_body
                        }
                        noticeDialog = context.getString(R.string.group_removed_title) to
                            context.getString(bodyRes, actor, group)
                    }
                }

                is RepositoryEffect.GroupDeleted -> {
                    val myId = ChatRepository.currentUserId
                    if (effect.actorId.isNotBlank() && effect.actorId != myId) {
                        val actor = effect.actorName.ifBlank {
                            context.getString(R.string.conv_sys_someone)
                        }
                        val group = effect.groupName.ifBlank {
                            context.getString(R.string.group_info_title)
                        }
                        noticeDialog = context.getString(R.string.group_deleted_title) to
                            context.getString(R.string.group_deleted_body, actor, group)
                    }
                }

                else -> Unit
            }
        }
    }

    // Kick the user back to the inbox (where the revocation banner is shown) if
    // this device is revoked while they are on a screen that is disabled once revoked.
    LaunchedEffect(deviceRevoked, currentEntry) {
        if (!deviceRevoked) return@LaunchedEffect
        val route = currentEntry?.destination?.route
        if (route in REVOKED_UNAVAILABLE_ROUTES) {
            navController.popBackStack(Routes.THREADS, inclusive = false)
        }
    }

    LaunchedEffect(profile != null, initialSync.isRunning) {
        if (profile != null && !initialSync.isRunning && navController.currentDestination?.route == Routes.ONBOARDING) {
            navController.navigate(Routes.THREADS) {
                popUpTo(Routes.ONBOARDING) { inclusive = true }
            }
        }
    }

    LaunchedEffect(deepLinkThreadId, profile != null) {
        val threadId = deepLinkThreadId ?: return@LaunchedEffect
        if (profile == null) return@LaunchedEffect

        // Matches the Fyne behaviour of resetting the stack to [inbox, thread]:
        // Back out of a notification-opened chat lands on the inbox, not on
        // whatever the user happened to be looking at hours ago.
        val isPendingInvite = ChatRepository.groups.value[threadId]?.isPendingInvite == true
        val destination = if (isPendingInvite) Routes.groupInvite(threadId) else Routes.conversation(threadId)
        navController.navigate(destination) {
            popUpTo(Routes.THREADS)
            launchSingleTop = true
        }
        onDeepLinkHandled()
    }

    // A share from another app. Addressed shares - a direct-share tap, which
    // names its conversation - go straight there; the rest stop at the picker.
    // Same stack reset as above: a share is a fresh errand, not a continuation of
    // whatever the user was last looking at.
    val share by PendingShare.pending.collectAsStateWithLifecycle()
    LaunchedEffect(share?.threadId, share != null, profile != null) {
        val payload = share ?: return@LaunchedEffect
        if (profile == null) return@LaunchedEffect

        val destination = payload.threadId
            ?.let { Routes.conversation(it) }
            ?: Routes.SHARE_TARGET
        navController.navigate(destination) {
            popUpTo(Routes.THREADS)
            launchSingleTop = true
        }
    }

    NavHost(
        navController = navController,
        startDestination = if (profile == null || initialSync.isRunning) Routes.ONBOARDING else Routes.THREADS,
        modifier = modifier,
    ) {
        composable(Routes.ONBOARDING) {
            OnboardingScreen(
                onDone = {
                    navController.navigate(Routes.THREADS) {
                        popUpTo(Routes.ONBOARDING) { inclusive = true }
                    }
                },
            )
        }

        composable(Routes.THREADS) {
            ThreadListScreen(
                onOpenThread = { navController.navigate(Routes.conversation(it)) },
                onOpenGroupInvite = { navController.navigate(Routes.groupInvite(it)) },
                onNewChat = { navController.navigate(Routes.NEW_CHAT) },
                onNewGroup = { navController.navigate(Routes.NEW_GROUP) },
                onOpenContacts = { navController.navigate(Routes.CONTACTS) },
                onAddContact = { navController.navigate(Routes.ADD_CONTACT) },
                onOpenDevices = { navController.navigate(Routes.DEVICES) },
                onOpenSettings = { navController.navigate(Routes.SETTINGS) },
            )
        }

        composable(
            route = Routes.CONVERSATION,
            arguments = listOf(navArgument(Routes.ARG_THREAD_ID) { type = NavType.StringType }),
        ) { entry ->
            ConversationScreen(
                threadId = entry.arguments?.getString(Routes.ARG_THREAD_ID).orEmpty(),
                onBack = { navController.popBackStack() },
                // A thread ID is either a group UUID or the other participant's
                // user UUID, and only the repository knows which.
                onOpenThreadInfo = { threadId ->
                    navController.navigate(
                        if (ChatRepository.isGroup(threadId)) Routes.groupInfo(threadId)
                        else Routes.contactProfile(threadId)
                    )
                },
                onOpenUserProfile = { navController.navigate(Routes.contactProfile(it)) },
                // Replaces the group rather than stacking on it, the same way a
                // notification tap does above: one conversation is not a
                // sub-screen of another, and Back from the DM landing on the
                // inbox keeps the engine's active thread honest - the group's
                // entry is gone, so nothing is on screen claiming to be open
                // that the engine no longer thinks is.
                onOpenDirectMessage = { userId ->
                    navController.navigate(Routes.conversation(userId)) {
                        popUpTo(Routes.THREADS)
                        launchSingleTop = true
                    }
                },
            )
        }

        composable(
            route = Routes.GROUP_INFO,
            arguments = listOf(navArgument(Routes.ARG_GROUP_ID) { type = NavType.StringType }),
        ) { entry ->
            GroupInfoScreen(
                groupId = entry.arguments?.getString(Routes.ARG_GROUP_ID).orEmpty(),
                onBack = { navController.popBackStack() },
                onOpenContact = { navController.navigate(Routes.contactProfile(it)) },
            )
        }

        composable(
            route = Routes.GROUP_INVITE,
            arguments = listOf(navArgument(Routes.ARG_GROUP_ID) { type = NavType.StringType }),
        ) { entry ->
            GroupInviteScreen(
                groupId = entry.arguments?.getString(Routes.ARG_GROUP_ID).orEmpty(),
                onBack = { navController.popBackStack() },
                onJoined = { groupId ->
                    navController.navigate(Routes.conversation(groupId)) {
                        popUpTo(Routes.THREADS)
                        launchSingleTop = true
                    }
                },
                onOpenContact = { navController.navigate(Routes.contactProfile(it)) },
            )
        }

        composable(
            route = Routes.CONTACT_PROFILE,
            arguments = listOf(navArgument(Routes.ARG_USER_ID) { type = NavType.StringType }),
        ) { entry ->
            ContactProfileScreen(
                userId = entry.arguments?.getString(Routes.ARG_USER_ID).orEmpty(),
                onBack = { navController.popBackStack() },
                onOpenGroup = { navController.navigate(Routes.groupInfo(it)) },
                // The profile and the conversation can each reach the other, so
                // without resetting to [inbox, thread] the back stack grows a
                // chat/profile/chat chain the user has to unwind one at a time.
                onMessage = { threadId ->
                    navController.navigate(Routes.conversation(threadId)) {
                        popUpTo(Routes.THREADS)
                        launchSingleTop = true
                    }
                },
            )
        }

        dialog(
            route = Routes.NEW_CHAT,
            // The sheet draws its own rounded surface against the bottom edge.
            dialogProperties = DialogProperties(usePlatformDefaultWidth = false),
        ) {
            NewChatSheet(
                onOpenThread = { navController.navigate(Routes.conversation(it)) },
                onNewGroup = { navController.navigate(Routes.NEW_GROUP) },
                onAddContact = { navController.navigate(Routes.ADD_CONTACT) },
                onDismiss = { navController.popBackStack(Routes.NEW_CHAT, inclusive = true) },
            )
        }

        composable(Routes.NEW_GROUP) {
            NewGroupScreen(
                onBack = { navController.popBackStack() },
                onCreated = { groupId ->
                    navController.navigate(Routes.conversation(groupId)) {
                        popUpTo(Routes.NEW_GROUP) { inclusive = true }
                    }
                },
            )
        }

        // The address book, which is a superset of the inbox: a paired contact
        // has no thread until someone says something.
        composable(Routes.CONTACTS) {
            ContactsScreen(
                onBack = { navController.popBackStack() },
                onOpenThread = { navController.navigate(Routes.conversation(it)) },
                onOpenProfile = { navController.navigate(Routes.contactProfile(it)) },
                onAddContact = { navController.navigate(Routes.ADD_CONTACT) },
            )
        }

        composable(Routes.ADD_CONTACT) {
            AddContactScreen(
                onBack = { navController.popBackStack() },
                onOpenThread = { userId ->
                    navController.navigate(Routes.conversation(userId)) {
                        popUpTo(Routes.THREADS)
                        launchSingleTop = true
                    }
                },
            )
        }

        composable(Routes.DEVICES) {
            DevicesScreen(onBack = { navController.popBackStack() })
        }

        composable(Routes.SHARE_TARGET) {
            ShareTargetScreen(
                // Addressing it is what makes the conversation's ViewModel claim
                // it; navigation alone would leave the payload unowned.
                // Addresses the payload and stops. Navigating here as well would
                // race the effect above, which reacts to exactly this change:
                // launchSingleTop only collapses a duplicate once the first
                // navigation has been applied, so two calls in the same frame
                // produce two back stack entries, two ViewModelStores and two
                // ConversationViewModels - and the one that claims the share is
                // not the one on screen.
                onPick = PendingShare::addressTo,
                onCancel = { navController.popBackStack(Routes.THREADS, inclusive = false) },
            )
        }

        composable(Routes.SETTINGS) {
            SettingsScreen(onBack = { navController.popBackStack() })
        }
    }

    noticeDialog?.let { (title, body) ->
        AlertDialog(
            onDismissRequest = { noticeDialog = null },
            title = { Text(title) },
            text = { Text(body) },
            confirmButton = {
                TextButton(onClick = { noticeDialog = null }) {
                    Text(stringResource(R.string.action_ok))
                }
            },
        )
    }

    val unmanageableId = unmanageableDeviceIds.firstOrNull()
    if (unmanageableId != null) {
        val device = devices.firstOrNull { it.id == unmanageableId }
        val label = device?.name?.takeIf(String::isNotBlank)
            ?: device?.primaryAddress?.takeIf(String::isNotBlank)
            ?: unmanageableId
        AlertDialog(
            onDismissRequest = { ChatRepository.setDeviceUnmanageable(unmanageableId, false) },
            title = { Text(stringResource(R.string.devices_unmanageable_title)) },
            text = { Text(stringResource(R.string.devices_unmanageable_body, label)) },
            confirmButton = {
                TextButton(
                    colors = ButtonDefaults.textButtonColors(
                        contentColor = MaterialTheme.colorScheme.error,
                    ),
                    onClick = {
                        ChatRepository.setDeviceUnmanageable(unmanageableId, false)
                        BounceApplication.scope.launch {
                            runCatching { EngineHolder.client?.revokeDevice(unmanageableId) }
                        }
                    },
                ) {
                    Text(stringResource(R.string.devices_unmanageable_remove))
                }
            },
            dismissButton = {
                TextButton(
                    onClick = { ChatRepository.setDeviceUnmanageable(unmanageableId, false) },
                ) {
                    Text(stringResource(R.string.devices_unmanageable_keep))
                }
            },
        )
    }
}

/**
 * Whether the app knows enough to choose between onboarding and the inbox.
 *
 * Waits for the engine's snapshot to be *installed*, not for a timeout. The
 * previous version polled EngineHolder.client and then allowed a fixed grace
 * period for a profile to turn up, which was wrong twice over: the client goes
 * non-null when the engine object is constructed, before GetInitialState has
 * been called at all, and the grace period then has to outlast that whole call.
 * It did not - GetInitialState has been measured on real hardware at 1490ms and
 * 1565ms against a 1500ms grace - so a cold start could fall through with no
 * profile loaded yet and open the first-run flow on an existing account, which
 * is the flash of setup that gets seen and then immediately corrected.
 *
 * There is no timeout now, because there is no safe thing to do on expiry:
 * guessing "no profile" is precisely the bug. If the engine never loads, the
 * loading screen stays up, which is honest - the service logs the failure and
 * moves to Phase.OFFLINE.
 */
@Composable
private fun rememberEngineReady(hasProfile: Boolean) = produceState(
    initialValue = false,
    key1 = hasProfile,
) {
    // Already known - a profile arriving later (a device finishing pairing) must
    // not drop the UI back to loading.
    if (hasProfile) {
        value = true
        return@produceState
    }
    ChatRepository.initialStateLoaded.first { it }
    value = true
}

/** The engine opens a database and starts Tor before it can answer anything. */
@Composable
private fun LoadingScreen(modifier: Modifier = Modifier) {
    Surface(modifier = modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
        Column(
            modifier = Modifier.fillMaxSize(),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.Center,
        ) {
            Image(
                painter = painterResource(R.drawable.ic_bounce_logo),
                contentDescription = stringResource(R.string.app_name),
                modifier = Modifier.size(96.dp),
            )
            Spacer(Modifier.height(32.dp))
            CircularProgressIndicator(modifier = Modifier.width(36.dp))
        }
    }
}

private const val TAG = "BounceNav"

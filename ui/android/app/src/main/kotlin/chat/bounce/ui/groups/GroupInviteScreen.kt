package chat.bounce.ui.groups

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import chat.bounce.R
import chat.bounce.ui.components.Avatar
import chat.bounce.ui.details.GroupInfoViewModel
import chat.bounce.ui.details.GroupInviteRow
import chat.bounce.ui.details.GroupMemberRow
import chat.bounce.ui.details.RejectGroupInviteDialog

/**
 * Dedicated screen for reviewing a pending group invitation before deciding
 * whether to join, reject, or permanently block the group.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun GroupInviteScreen(
    groupId: String,
    onBack: () -> Unit,
    onJoined: (String) -> Unit,
    onOpenContact: (String) -> Unit,
) {
    val factory = remember(groupId) { GroupInfoViewModel.factory(groupId) }
    val viewModel: GroupInfoViewModel = viewModel(key = "invite-$groupId", factory = factory)
    val state by viewModel.state.collectAsStateWithLifecycle()

    var rejecting by remember { mutableStateOf(false) }

    // Once accepted, move straight into the live group conversation. If the
    // invite disappears (rejected, blocked, revoked, or rolled back), exit.
    LaunchedEffect(state.loading, state.exists, state.isPendingInvite) {
        if (state.loading) return@LaunchedEffect
        when {
            !state.exists -> onBack()
            !state.isPendingInvite -> onJoined(groupId)
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(stringResource(R.string.group_invite_title)) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(
                            Icons.AutoMirrored.Filled.ArrowBack,
                            contentDescription = stringResource(R.string.action_back),
                        )
                    }
                },
            )
        },
    ) { padding ->
        if (!state.exists) {
            Box(
                modifier = Modifier.padding(padding).fillMaxSize(),
                contentAlignment = Alignment.Center,
            ) {
                if (!state.loading) {
                    Text(
                        text = stringResource(R.string.group_info_missing),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            return@Scaffold
        }

        LazyColumn(
            modifier = Modifier.padding(padding).fillMaxSize(),
            contentPadding = PaddingValues(bottom = 32.dp),
        ) {
            item {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 24.dp, vertical = 24.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                ) {
                    Text(
                        text = if (state.invitedByName.isEmpty()) {
                            stringResource(R.string.group_invite_generic)
                        } else {
                            stringResource(R.string.group_invite_by, state.invitedByName)
                        },
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        textAlign = TextAlign.Center,
                    )
                    Spacer(Modifier.height(16.dp))
                    Avatar(
                        fileIds = state.imageIds,
                        fallbackId = state.groupId,
                        fallbackName = state.name,
                        size = 128.dp,
                    )
                    Spacer(Modifier.height(16.dp))
                    Text(
                        text = state.name,
                        style = MaterialTheme.typography.headlineSmall,
                        textAlign = TextAlign.Center,
                    )
                    Spacer(Modifier.height(24.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Button(
                            onClick = viewModel::acceptInvite,
                            modifier = Modifier.weight(1f),
                        ) {
                            Text(stringResource(R.string.group_invite_join))
                        }
                        OutlinedButton(
                            onClick = { rejecting = true },
                            colors = ButtonDefaults.outlinedButtonColors(
                                contentColor = MaterialTheme.colorScheme.error,
                            ),
                            modifier = Modifier.weight(1f),
                        ) {
                            Text(stringResource(R.string.group_invite_reject))
                        }
                    }
                }
            }

            if (state.members.isNotEmpty()) {
                item {
                    HorizontalDivider()
                    InviteSectionTitle(stringResource(R.string.group_invite_current_members))
                }
                items(state.members, key = { "member-${it.id}" }) { member ->
                    InviteMemberRow(
                        member = member,
                        onOpen = if (member.isSelf) null else ({ onOpenContact(member.id) }),
                    )
                }
            }

            if (state.invites.isNotEmpty()) {
                item {
                    HorizontalDivider(Modifier.padding(top = 8.dp))
                    InviteSectionTitle(stringResource(R.string.group_invite_pending_invites))
                }
                items(state.invites, key = { "invite-${it.id}" }) { invite ->
                    PendingInviteeRow(invite = invite)
                }
            }
        }
    }

    if (rejecting) {
        RejectGroupInviteDialog(
            onDismiss = { rejecting = false },
            onConfirm = { blockPermanently ->
                rejecting = false
                if (blockPermanently) viewModel.blockGroup() else viewModel.declineInvite()
            },
        )
    }
}

@Composable
private fun InviteSectionTitle(title: String) {
    Text(
        text = title,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(start = 24.dp, end = 24.dp, top = 20.dp, bottom = 8.dp),
    )
}

@Composable
private fun InviteMemberRow(
    member: GroupMemberRow,
    onOpen: (() -> Unit)?,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .then(if (onOpen != null) Modifier.clickable(onClick = onOpen) else Modifier)
            .padding(horizontal = 24.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Avatar(
            fileIds = member.imageIds,
            fallbackId = member.id,
            fallbackName = member.name,
            size = 40.dp,
            online = if (member.isSelf) null else member.online,
        )
        Column(Modifier.weight(1f).padding(start = 16.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(text = member.name, style = MaterialTheme.typography.bodyLarge)
                if (member.isAdmin) {
                    Text(
                        text = stringResource(R.string.group_info_admin),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.padding(start = 8.dp),
                    )
                }
            }
            if (member.isSelf) {
                Text(
                    text = stringResource(R.string.conv_sys_you),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

@Composable
private fun PendingInviteeRow(invite: GroupInviteRow) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Avatar(
            fileIds = invite.imageIds,
            fallbackId = invite.id,
            fallbackName = invite.name,
            size = 40.dp,
        )
        Text(
            text = invite.name,
            style = MaterialTheme.typography.bodyLarge,
            modifier = Modifier.padding(start = 16.dp),
        )
    }
}

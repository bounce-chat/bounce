package chat.bounce.ui.contacts

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.util.Log
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.ContentCopy
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.PrimaryTabRow
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Tab
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import chat.bounce.BounceApplication
import chat.bounce.R
import chat.bounce.data.ChatRepository
import chat.bounce.data.RepositoryEffect
import chat.bounce.data.awaitNetworkOnline
import chat.bounce.engine.EngineHolder
import chat.bounce.ui.qr.QrCodeImage
import chat.bounce.ui.qr.QrScannerContent
import kotlinx.coroutines.launch

/**
 * Add a contact by exchanging a one-shot pairing code.
 *
 * There is no directory to look anyone up in - a Bounce identity is an onion
 * address, and the only way to learn one is for the other device to hand it
 * over. That is why this screen is symmetric: one side shows, the other scans,
 * and both have to be running at the same moment for the handshake to land.
 *
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AddContactScreen(
    onBack: () -> Unit,
    onOpenThread: (String) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbars = remember { SnackbarHostState() }

    var tab by rememberSaveable { mutableStateOf(0) }

    // Canonical flow: if a contact finishes pairing while we are still on
    // Add Contact (either from My code or Scan), go straight to their DM.
    LaunchedEffect(Unit) {
        ChatRepository.effects.collect { effect ->
            if (effect is RepositoryEffect.UserAdded) {
                EngineHolder.client?.let { client ->
                    runCatching {
                        client.setOpenDM(effect.userId, true)
                        client.userConnectionDesired(effect.userId)
                    }
                }
                onOpenThread(effect.userId)
            }
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(stringResource(R.string.add_contact)) },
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
        snackbarHost = { SnackbarHost(snackbars) },
    ) { padding ->
        Column(
            modifier = Modifier
                .padding(padding)
                .fillMaxSize(),
        ) {
            PrimaryTabRow(selectedTabIndex = tab) {
                Tab(
                    selected = tab == 0,
                    onClick = { tab = 0 },
                    text = { Text(stringResource(R.string.add_contact_tab_my_code)) },
                )
                Tab(
                    selected = tab == 1,
                    onClick = { tab = 1 },
                    text = { Text(stringResource(R.string.add_contact_tab_scan)) },
                )
            }

            Column(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth()
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = 24.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Spacer(Modifier.height(16.dp))
                if (tab == 0) {
                    MyCodeTab(
                        onCopied = {
                            scope.launch {
                                snackbars.showSnackbar(
                                    context.getString(R.string.copied_to_clipboard)
                                )
                            }
                        },
                    )
                } else {
                    ScanTab()
                }
                Spacer(Modifier.height(24.dp))
            }
        }
    }
}

@Composable
private fun MyCodeTab(onCopied: () -> Unit) {
    val context = LocalContext.current

    // Every call to newAddUserString() invalidates the previous secret, so it is
    // fetched once per visit to this screen and never on recomposition.
    val code by produceState<String?>(null) {
        value = runCatching { EngineHolder.client?.newAddUserString() }.getOrNull()
    }

    val offer = code
    if (offer == null) {
        CircularProgressIndicator(Modifier.padding(vertical = 48.dp))
        return
    }

    Text(
        text = stringResource(R.string.add_contact_share_instructions),
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
    )
    Spacer(Modifier.height(20.dp))

    QrCodeImage(content = offer, modifier = Modifier.size(280.dp))

    Spacer(Modifier.height(20.dp))
    OutlinedTextField(
        value = offer,
        onValueChange = {},
        readOnly = true,
        singleLine = false,
        maxLines = 3,
        label = { Text(stringResource(R.string.add_contact_code_label)) },
        trailingIcon = {
            IconButton(
                onClick = {
                    context.copyToClipboard(context.getString(R.string.add_contact), offer)
                    onCopied()
                }
            ) {
                Icon(
                    Icons.Filled.ContentCopy,
                    contentDescription = stringResource(R.string.action_copy),
                )
            }
        },
        modifier = Modifier.fillMaxWidth(),
    )

    Spacer(Modifier.height(16.dp))
    Text(
        text = stringResource(R.string.add_contact_both_online),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
    )
}

@Composable
private fun ScanTab() {
    var submitting by rememberSaveable { mutableStateOf(false) }
    var rejected by rememberSaveable { mutableStateOf(false) }
    var errorMessage by rememberSaveable { mutableStateOf<String?>(null) }
    var scanAttempt by rememberSaveable { mutableIntStateOf(0) }

    LaunchedEffect(Unit) {
        ChatRepository.effects.collect { effect ->
            if (effect is RepositoryEffect.AddUserRejected) {
                submitting = false
                rejected = true
                scanAttempt++
            }
        }
    }

    if (submitting) {
        Spacer(Modifier.height(32.dp))
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.Center,
        ) {
            CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
            Text(
                text = stringResource(R.string.add_contact_sending),
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier.padding(start = 12.dp),
            )
        }
        Spacer(Modifier.height(16.dp))
        Text(
            text = stringResource(R.string.add_contact_both_online),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
        return
    }

    if (rejected) {
        Text(
            text = stringResource(R.string.add_contact_rejected),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.error,
            textAlign = TextAlign.Center,
        )
        Spacer(Modifier.height(12.dp))
    } else if (errorMessage != null) {
        Text(
            text = stringResource(R.string.add_contact_failed, errorMessage.orEmpty()),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.error,
            textAlign = TextAlign.Center,
        )
        Spacer(Modifier.height(12.dp))
    }

    key(scanAttempt) {
        QrScannerContent(
            onResult = { code ->
                submitting = true
                rejected = false
                errorMessage = null
                val client = EngineHolder.client
                if (client == null) {
                    submitting = false
                    errorMessage = "Engine not started"
                    scanAttempt++
                    return@QrScannerContent
                }
                // Run on the application scope so navigating away while dialing
                // over Tor does not cancel an in-flight contact request.
                BounceApplication.scope.launch {
                    if (!awaitNetworkOnline()) {
                        Log.w(TAG, "network never came online, dropping add user request")
                        submitting = false
                        scanAttempt++
                        return@launch
                    }
                    runCatching { client.requestToAddUser(code) }.onFailure { err ->
                        Log.w(TAG, "add user request failed", err)
                        submitting = false
                        errorMessage = err.message ?: err.javaClass.simpleName
                        scanAttempt++
                    }
                }
            },
            modifier = Modifier.fillMaxWidth(),
        )
    }

    Text(
        text = stringResource(R.string.add_contact_both_online),
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
    )
}

private const val TAG = "AddContact"

private fun Context.copyToClipboard(label: String, text: String) {
    val manager = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
    manager.setPrimaryClip(ClipData.newPlainText(label, text))
}

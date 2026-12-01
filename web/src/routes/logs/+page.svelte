<script lang="ts">
	import { ScrollText, RefreshCw, Download, FileSearch } from '@lucide/svelte';
	import { api, fmtCost, fmtTs } from '#lib/api.js';
	import { t } from '#lib/stores.svelte.js';
	import LogContentModal from '#lib/components/LogContentModal.svelte';
	import { page } from '$app/state';

	let openLog = $state<string | null>(null);

	let logs = $state<any[]>([]);
	let loading = $state(true);
	// filter awal bisa dari URL, mis. /logs?status=5xx (tautan dari Ringkasan)
	let fUser = $state(page.url.searchParams.get('user') ?? '');
	let fProvider = $state(page.url.searchParams.get('provider') ?? '');
	let fStatus = $state(page.url.searchParams.get('status') ?? '');

	async function load() {
		loading = true;
		const q = new URLSearchParams({ limit: '200' });
		if (fUser) q.set('user', fUser);
		if (fProvider) q.set('provider', fProvider);
		if (fStatus) q.set('status', fStatus);
		try {
			const res = await api.get('/api/admin/logs?' + q.toString());
			logs = res.logs || [];
		} catch { /* */ }
		loading = false;
	}
	$effect(() => { load(); });
</script>

<svelte:head><title>{t('logs')} — JenderalRouter</title></svelte:head>

<div class="page-head">
	<h1 class="page-title"><ScrollText size={20} /> {t('logs')}</h1>
	<div class="row">
		<a class="btn ghost" href="/api/admin/logs/export.csv" download><Download size={15} /> {t('export_csv')}</a>
		<button class="btn" onclick={load}><RefreshCw size={15} /></button>
	</div>
</div>

<div class="card" style="margin-bottom:14px">
	<div class="row">
		<input style="max-width:200px" bind:value={fUser} placeholder="{t('user')} (email / id)" onkeydown={(e) => e.key === 'Enter' && load()} />
		<input style="max-width:170px" bind:value={fProvider} placeholder={t('provider')} />
		<select style="max-width:120px" bind:value={fStatus}>
			<option value="">{t('status')}</option>
			<option value="2xx">2xx</option>
			<option value="4xx">4xx</option>
			<option value="5xx">5xx</option>
		</select>
		<button class="btn" onclick={load}>Terapkan</button>
	</div>
	<div class="muted small" style="margin-top:6px">
		Isi request hanya dicatat bila pencatatan isi dinyalakan (global di Pengaturan, atau per user/API key di detail user),
		disimpan 7 hari, dan setiap pembukaannya tercatat di audit log. Selain itu hanya metadata (privasi, NFR-14).
	</div>
</div>

<div class="card table-wrap">
	{#if loading}
		<span class="spinner dark"></span> {t('loading')}…
	{:else}
		<table>
			<thead>
				<tr><th>{t('time')}</th><th>{t('user')}</th><th>{t('requested')}</th><th>{t('provider')}</th><th>{t('model')}</th><th>{t('status')}</th><th>{t('latency')}</th><th>TTFT</th><th>{t('tokens')}</th><th>{t('cost')}</th><th>{t('attempts')}</th><th>Isi</th></tr>
			</thead>
			<tbody>
				{#each logs as l (l.id)}
					<tr>
						<td class="mono">{fmtTs(l.ts)}</td>
						<td class="who">
							{#if l.user_email}
								<button class="link-user" title="Saring log user ini" onclick={() => { fUser = l.user_id; load(); }}>{l.user_email}</button>
							{:else if l.user_id}
								<span class="muted">user #{l.user_id} (dihapus)</span>
							{:else}
								<span class="muted">—</span>
							{/if}
							<div class="src">
								{#if l.key_id}
									<span class="chip api" title="API key {l.key_prefix}…">API · {l.key_name || l.key_prefix || 'key #' + l.key_id}</span>
								{:else}
									<span class="chip chat">Chat</span>
								{/if}
							</div>
						</td>
						<td class="mono">{l.requested_model}</td>
						<td>{l.provider_name}</td>
						<td class="mono">{l.model_name}</td>
						<td><span class="badge {+l.status >= 200 && +l.status < 400 ? 'ok' : +l.status >= 500 || +l.status === 0 ? 'err' : 'warn'}">{l.status}{l.error_code ? ' · ' + l.error_code : ''}</span></td>
						<td>{l.latency_ms} ms</td>
						<td>{l.ttft_ms} ms</td>
						<td>{l.tokens_in}/{l.tokens_out}</td>
						<td>{fmtCost(l.cost_usd)}</td>
						<td>{l.attempts}</td>
						<td>
							{#if l.has_content}
								<button class="btn ghost sm" onclick={() => (openLog = l.id)} title="Lihat isi request & jawaban"><FileSearch size={13} /></button>
							{/if}
						</td>
					</tr>
				{:else}
					<tr><td colspan="12" class="muted">{t('no_data')}</td></tr>
				{/each}
			</tbody>
		</table>
	{/if}
</div>

{#if openLog}<LogContentModal logId={openLog} onclose={() => (openLog = null)} />{/if}

<style>
	.who { max-width: 220px; }
	.link-user {
		all: unset; cursor: pointer; font-weight: 600; word-break: break-all; color: var(--text);
	}
	.link-user:hover { color: var(--accent-2); text-decoration: underline; }
	.src { margin-top: 3px; }
	.chip {
		display: inline-block; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
		font-size: 11px; font-weight: 600; padding: 1px 7px; border-radius: 999px; vertical-align: middle;
	}
	.chip.api { color: #0ea5e9; background: color-mix(in srgb, #0ea5e9 14%, transparent); }
	.chip.chat { color: #10b981; background: color-mix(in srgb, #10b981 14%, transparent); }
</style>

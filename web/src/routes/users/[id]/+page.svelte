<script lang="ts">
	import { UserRound, ArrowLeft, Activity, Coins, Gauge, AlertTriangle, Timer, KeyRound, RefreshCw, MessagesSquare, ShieldAlert, FileSearch, MessageCircleQuestion, Paperclip } from '@lucide/svelte';
	import { page } from '$app/state';
	import { api, fmtNum, fmtCost, fmtTs, md } from '#lib/api.js';
	import { t, toast } from '#lib/stores.svelte.js';
	import Stat from '#lib/components/Stat.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import LogContentModal from '#lib/components/LogContentModal.svelte';

	const RANGES = [1, 7, 30, 90];

	let days = $state(30);
	let res = $state<any>(null);
	let loading = $state(true);

	async function reload() {
		loading = true;
		try {
			res = await api.get(`/api/admin/users/${page.params.id}/usage?days=${days}`);
		} catch (e: any) {
			toast(e.message, 'err');
			res = null;
		} finally {
			loading = false;
		}
	}
	$effect(() => { void days; void page.params.id; reload(); });

	// ---- jatah per 5 jam (akun prabayar / Unsoed): res.cloud ----
	let nowMs = $state(Date.now());
	$effect(() => {
		const t = setInterval(() => (nowMs = Date.now()), 30_000);
		return () => clearInterval(t);
	});
	const cloudPasses = $derived(
		[...(res?.cloud?.passes ?? [])].sort((a: any, b: any) => (a.free === b.free ? 0 : a.free ? 1 : -1))
	);
	const cloudPerWindow = $derived(cloudPasses.reduce((n: number, p: any) => n + (p.window_hours > 0 ? p.requests_total : 0), 0));
	const cloudUsed = $derived(cloudPasses.reduce((n: number, p: any) => n + (p.requests_used || 0), 0));
	const passPct = (p: any) => (p.requests_total > 0 ? Math.min(100, (p.requests_used / p.requests_total) * 100) : 0);
	const hhmm = (iso: string) => new Date(iso).toLocaleTimeString('id-ID', { hour: '2-digit', minute: '2-digit' });
	const until = (iso: string) => {
		const m = Math.max(0, Math.round((new Date(iso).getTime() - nowMs) / 60_000));
		return m >= 60 ? `${Math.floor(m / 60)} j ${m % 60} m` : `${m} m`;
	};
	const daysLeft = (iso: string) => Math.max(0, Math.ceil((new Date(iso).getTime() - nowMs) / 86_400_000));

	// ---- riwayat chat (setiap akses tercatat di audit log) ----
	let convs = $state<any[] | null>(null);
	let convErr = $state('');
	let convSearch = $state('');
	let openConv = $state<any>(null);
	let convLoading = $state(0);
	$effect(() => {
		const id = page.params.id;
		convs = null;
		convErr = '';
		api.get(`/api/admin/users/${id}/conversations`)
			.then((r) => (convs = r.conversations || []))
			.catch((e) => (convErr = e.message));
	});
	const convFiltered = $derived(
		(convs || []).filter((c) => !convSearch || c.title.toLowerCase().includes(convSearch.toLowerCase()))
	);
	async function viewConv(c: any) {
		convLoading = c.id;
		try { openConv = await api.get(`/api/admin/users/${page.params.id}/conversations/${c.id}`); }
		catch (e: any) { toast(e.message, 'err'); }
		convLoading = 0;
	}

	// ---- pertanyaan user ke AI (isi request API yang dicatat + chat web) ----
	let qs = $state<any[] | null>(null);
	let qErr = $state('');
	let qLogging = $state(true);
	let qDays = $state(7);
	let qSearch = $state('');
	let qSource = $state<'all' | 'desktop' | 'api' | 'chat'>('all');
	let qAuto = $state(false);
	let qShown = $state(30);
	let qOpen = $state<Record<number, boolean>>({});
	// '' = terbaru; selain itu YYYY-MM-DD (zona waktu router)
	let qDay = $state('');
	let qDayList = $state<{ day: string; requests: number; chats: number }[]>([]);
	function dayLabel(d: string) {
		const [y, m, dd] = d.split('-').map(Number);
		return new Date(y, m - 1, dd).toLocaleDateString('id-ID', { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
	}
	function pickDay(d: string) {
		qDay = d;
		qShown = 30;
		loadQuestions();
	}
	function stepDay(dir: number) {
		const all = ['', ...qDayList.map((d) => d.day)];
		const i = all.indexOf(qDay);
		const next = all[i + dir];
		if (i >= 0 && next !== undefined) pickDay(next);
	}
	function loadQuestions() {
		const id = page.params.id;
		qs = null;
		qErr = '';
		api.get(`/api/admin/users/${id}/questions${qDay ? `?day=${qDay}` : ''}`)
			.then((r) => {
				qs = r.questions || [];
				qLogging = !!r.logging;
				qDays = r.retention_days || 7;
				qDayList = r.days || [];
			})
			.catch((e) => (qErr = e.message));
	}
	$effect(() => { void page.params.id; qDay = ''; loadQuestions(); });
	const qFiltered = $derived(
		(qs || []).filter(
			(q) =>
				(qSource === 'all' || q.source === qSource) &&
				(qAuto || q.kind === 'question' || !q.kind) &&
				(!qSearch || q.question.toLowerCase().includes(qSearch.toLowerCase()))
		)
	);

	const u = $derived(res?.user);
	const us = $derived(res?.usage);
	const maxReq = $derived(Math.max(1, ...((us?.per_day || []) as any[]).map((d) => d.requests)));
	const keyName = (id: string | number) => {
		const k = (res?.keys || []).find((x: any) => String(x.id) === String(id));
		return k ? `${k.prefix}… ${k.name}` : id ? `#${id}` : '-';
	};
	// ---- pencatatan isi request API (opt-in, disimpan 7 hari) ----
	let openLog = $state<string | null>(null);
	let toggling = $state('');
	async function setUserLogContent(on: boolean) {
		toggling = 'user';
		try {
			await api.put(`/api/admin/users/${page.params.id}/log-content`, { enabled: on });
			res.log_content = on;
			toast(on ? 'Pencatatan isi request user dinyalakan' : 'Pencatatan isi request user dimatikan', 'ok');
		} catch (e: any) { toast(e.message, 'err'); }
		toggling = '';
	}
	async function setKeyLogContent(k: any, on: boolean) {
		toggling = 'key' + k.id;
		try {
			await api.put(`/api/admin/keys/${k.id}/log-content`, { enabled: on });
			k.log_content = on;
		} catch (e: any) { toast(e.message, 'err'); }
		toggling = '';
	}

	const pct = (used: number, limit: number) => (limit > 0 ? Math.min(100, (used / limit) * 100) : 0);
	const statusClass = (s: string) => (+s >= 200 && +s < 400 ? 'ok' : +s >= 500 || +s === 0 ? 'err' : 'warn');
</script>

<svelte:head><title>{u ? u.email : t('users')} — JenderalRouter</title></svelte:head>

<div class="page-head">
	<h1 class="page-title"><UserRound size={20} /> {u ? u.email : 'Detail user'}</h1>
	<div class="row">
		<a class="btn ghost sm" href="/users"><ArrowLeft size={13} /> {t('users')}</a>
		<button class="btn ghost sm" onclick={reload}><RefreshCw size={13} /> Muat ulang</button>
	</div>
</div>

{#if u}
	<div class="kv" style="margin-bottom:12px">
		<span class="badge {u.role === 'super_admin' ? 'err' : 'info'}">{u.role}</span>
		{#if u.status === 'active'}<span class="badge ok"><span class="dot"></span>active</span>
		{:else}<span class="badge warn">{u.status}</span>{/if}
		<span class="muted small">dibuat {fmtTs(u.created_at)}</span>
		<span class="grow"></span>
		<span class="muted small">Rentang:</span>
		{#each RANGES as r (r)}
			<button class="btn sm" class:ghost={days !== r} onclick={() => (days = r)}>{r} hari</button>
		{/each}
	</div>
{/if}

{#if loading && !res}
	<div class="card"><span class="spinner dark"></span> {t('loading')}…</div>
{:else if res}
	<div class="grid cols-4">
		<Stat icon={Activity} label="Request ({days} hari)" value={fmtNum(us.totals.requests)} />
		<Stat icon={Coins} label="Token ({days} hari)" value={fmtNum(us.totals.tokens_in + us.totals.tokens_out)}
			sub="{fmtNum(us.totals.tokens_in)} in · {fmtNum(us.totals.tokens_out)} out" />
		<Stat icon={Coins} label="Biaya ({days} hari)" value={fmtCost(us.totals.cost_usd)} />
		<Stat icon={AlertTriangle} label={t('error_rate')} value={(us.error_rate * 100).toFixed(1) + '%'}
			sub="{fmtNum(us.totals.errors)} error" />
	</div>
	<div class="grid cols-4" style="margin-top:14px">
		<Stat icon={Timer} label="p50 {t('latency')}" value={(us.totals.p50_latency_ms || 0) + ' ms'} />
		<Stat icon={Timer} label="p95 {t('latency')}" value={(us.totals.p95_latency_ms || 0) + ' ms'} />
		<Stat icon={KeyRound} label="API key aktif" value={String((res.keys || []).filter((k: any) => !k.revoked_at).length)}
			sub="{(res.keys || []).length} total" />
		<Stat icon={Activity} label="Model dipakai" value={String(us.per_model.length)} />
	</div>

	<div class="card" style="margin-top:14px">
		<h2>Request {t('per_day')}</h2>
		<div class="bar-chart">
			{#each us.per_day as d (d.day)}
				<div class="bar" style="height:{Math.max(4, (d.requests / maxReq) * 100)}%"
					data-tip="{d.day}: {d.requests} req · {fmtNum(d.tokens_in + d.tokens_out)} token · {fmtCost(d.cost_usd)}"></div>
			{:else}
				<span class="muted small">{t('no_data')}</span>
			{/each}
		</div>
	</div>

	{#if res.cloud}
		{@const c = res.cloud}
		<div class="card" style="margin-top:14px">
			<div class="kv">
				<h2 style="margin:0"><Timer size={16} /> Kuota per {c.window_hours} jam</h2>
				<span class="grow"></span>
				<span class="badge info">{c.prepaid ? 'prabayar · semua model' : `Unsoed · ${(c.models ?? []).join(', ')}`}</span>
			</div>
			<div class="csum small">
				<div><span class="muted">Jatah per jendela</span><b class="mono">{fmtNum(cloudPerWindow)}</b></div>
				<div><span class="muted">Terpakai di jendela ini</span><b class="mono">{fmtNum(cloudUsed)}</b></div>
				<div><span class="muted">Sisa sekarang</span><b class="mono" class:hotx={c.requests_left === 0}>{fmtNum(c.requests_left)}</b></div>
				<div><span class="muted">Paket berbayar</span><b>{c.paid ? c.paid.name : '—'}</b></div>
			</div>
			{#each cloudPasses as p (p.plan_code + p.name + p.starts_at)}
				<div class="quota">
					<div class="kv small">
						<strong>{p.free ? 'Gratis' : `Paket ${p.name}`}</strong>
						<span class="muted mono">{p.plan_code}</span>
						<span class="grow"></span>
						{#if p.window_hours > 0}
							{#if p.window_resets_at}
								<span class={p.requests_left === 0 ? 'badge err' : 'badge ok'}>{p.requests_left === 0 ? 'habis' : 'jendela berjalan'}</span>
							{:else}
								<span class="badge">belum dipakai</span>
							{/if}
						{/if}
					</div>
					<div class="qrow small">
						<span class="qlbl muted">Request</span>
						<div class="meter"><div class="fill" class:hot={passPct(p) >= 90} style="width:{passPct(p)}%"></div></div>
						<span class="mono">{fmtNum(p.requests_used)} / {fmtNum(p.requests_total)}{p.window_hours > 0 ? ` per ${p.window_hours} jam` : ''}</span>
					</div>
					<div class="pgrid small">
						<span class="muted">Sisa</span><span class="mono">{fmtNum(p.requests_left)} request</span>
						{#if p.window_hours > 0}
							<span class="muted">Jendela</span>
							<span>
								{#if p.window_started_at && p.window_resets_at}
									mulai {hhmm(p.window_started_at)} · terisi penuh lagi {hhmm(p.window_resets_at)}
									<span class="muted">(dalam {until(p.window_resets_at)})</span>
								{:else}
									belum berjalan — jendela {p.window_hours} jam dimulai saat request pertama
								{/if}
							</span>
						{/if}
						<span class="muted">Model</span>
						<span class="mono">{(p.models ?? []).length ? p.models.join(', ') : 'semua model'}</span>
						<span class="muted">Berlaku</span>
						<span>
							{#if p.expires_at}
								{fmtTs(p.starts_at)} – {fmtTs(p.expires_at)} <span class="muted">(sisa {daysLeft(p.expires_at)} hari)</span>
							{:else}
								sejak {fmtTs(p.starts_at)} · tanpa batas waktu
							{/if}
						</span>
					</div>
				</div>
			{:else}
				<div class="muted small">Belum ada pass aktif.</div>
			{/each}
			<div class="muted small cnote">
				Jatah dihitung per jendela bergulir {c.window_hours} jam: jendela dimulai pada request pertama, dan saat berakhir
				pemakaian kembali ke 0. Jatah gratis dan paket dijumlahkan.
				{#if c.other_models_use_quota}Model lain tetap memakai kuota akun di bawah.{:else}Akun ini hanya bisa memakai model Cloud, dan semuanya dihitung di jatah di atas.{/if}
			</div>
		</div>
	{/if}

	<!-- akun dengan aturan Cloud AI tidak memakai kuota akun: kartunya disembunyikan -->
	{#if !res.cloud || res.cloud.other_models_use_quota}
	<div class="card" style="margin-top:14px">
		<h2><Gauge size={16} /> {t('quota')}{#if res.cloud} akun (model lain){/if}</h2>
		{#each res.quotas as q (q.id)}
			<div class="quota">
				<div class="kv small">
					<strong>{q.period === '5h' ? 'Per 5 jam' : q.period === 'day' ? 'Harian' : 'Bulanan'}</strong>
					<span class="grow"></span>
					{#if q.reset_at}<span class="muted">reset {fmtTs(q.reset_at)}</span>{/if}
				</div>
				{#each [
					{ lbl: 'Token', used: q.used_tokens, limit: q.token_limit, fmt: fmtNum },
					{ lbl: 'Request', used: q.used_requests, limit: q.request_limit, fmt: fmtNum },
					{ lbl: 'Biaya', used: q.used_cost, limit: q.cost_limit_usd, fmt: fmtCost }
				] as m (m.lbl)}
					<div class="qrow small">
						<span class="qlbl muted">{m.lbl}</span>
						<div class="meter"><div class="fill" class:hot={pct(m.used, m.limit) >= 90} style="width:{pct(m.used, m.limit)}%"></div></div>
						<span class="mono">{m.fmt(m.used)} / {m.limit > 0 ? m.fmt(m.limit) : '∞'}</span>
					</div>
				{/each}
			</div>
		{:else}
			<div class="muted small">Belum ada kuota — pemakaian tanpa batas. Atur dari halaman {t('users')}.</div>
		{/each}
	</div>
	{/if}

	<div class="card" style="margin-top:14px">
		<div class="kv" style="margin-bottom:8px">
			<h2 style="margin:0"><MessageCircleQuestion size={16} /> Pertanyaan ke AI</h2>
			{#if qs}<span class="muted small">{qFiltered.length} pertanyaan</span>{/if}
			<span class="grow"></span>
			<div class="seg" role="tablist" aria-label="sumber">
				<button class:on={qSource === 'all'} onclick={() => (qSource = 'all')}>Semua</button>
				<button class:on={qSource === 'desktop'} onclick={() => (qSource = 'desktop')}>JenderalCode Desktop</button>
				<button class:on={qSource === 'api'} onclick={() => (qSource = 'api')}>API key</button>
				<button class:on={qSource === 'chat'} onclick={() => (qSource = 'chat')}>Chat web</button>
			</div>
			<label class="small qauto" title="Enhance prompt dan pesan commit AI yang dikirim aplikasi JenderalCode">
				<input type="checkbox" bind:checked={qAuto} /> request otomatis
			</label>
			<input style="max-width:220px" bind:value={qSearch} placeholder="cari pertanyaan…" aria-label="cari pertanyaan" />
			<button class="btn ghost sm" onclick={loadQuestions} title="Muat ulang"><RefreshCw size={13} /></button>
		</div>
		<div class="kv qday" style="margin-bottom:8px">
			<span class="muted small">Hari:</span>
			<button class="btn ghost sm" onclick={() => stepDay(1)} disabled={qDay === (qDayList.at(-1)?.day ?? '')} title="Hari sebelumnya">‹</button>
			<select value={qDay} onchange={(e) => pickDay((e.currentTarget as HTMLSelectElement).value)} aria-label="pilih hari">
				<option value="">Terbaru (semua hari)</option>
				{#each qDayList as d (d.day)}
					<option value={d.day}>{dayLabel(d.day)} · {d.requests} request{d.chats ? ` · ${d.chats} chat web` : ''}</option>
				{/each}
			</select>
			<button class="btn ghost sm" onclick={() => stepDay(-1)} disabled={qDay === ''} title="Hari berikutnya">›</button>
			{#if qDay}<button class="btn ghost sm" onclick={() => pickDay('')}>Kembali ke terbaru</button>{/if}
		</div>
		<p class="muted small" style="margin:0 0 10px">
			<ShieldAlert size={12} style="vertical-align:-2px" />
			Pesan terakhir user di setiap request (chat JenderalCode Desktop & API key, {qDays} hari terakhir, hanya saat pencatatan isi menyala) dan di chat web.
			Tanpa pilihan hari, daftar memuat request terbaru (bisa hanya sehari bila agen dipakai intens); pilih hari untuk melihat riwayat sebelumnya. Langkah agen dengan pertanyaan yang sama digabung. Bersifat pribadi: setiap kali daftar ini dibuka tercatat di audit log.
		</p>
		{#if !qLogging}
			<p class="small qwarn">Pencatatan isi untuk user ini mati: pertanyaan baru lewat API key/aplikasi tidak tercatat. Nyalakan di kartu "Pencatatan isi request API".</p>
		{/if}
		{#if qErr}
			<span class="muted small">{qErr}</span>
		{:else if !qs}
			<span class="spinner dark"></span>
		{:else}
			<ul class="qlist">
				{#each qFiltered.slice(0, qShown) as q, i (q.source + (q.log_id || q.ts) + i)}
					<li>
						<div class="qmeta small">
							<span class="mono">{fmtTs(q.ts)}</span>
							{#if q.source === 'chat'}
								<span class="badge">Chat web</span>
								{#if q.conversation_title}<span class="muted">{q.conversation_title}</span>{/if}
							{:else if q.source === 'desktop'}
								<span class="badge">JenderalCode Desktop</span>
								<span class="muted">{(q.key_name || '').replace(/^JenderalCode Desktop · /, '')}</span>
							{:else}
								<span class="badge">{q.key_name || 'API key'}</span>
							{/if}
							{#if q.kind === 'enhance'}<span class="badge warn">Enhance prompt</span>{/if}
							{#if q.kind === 'commit'}<span class="badge warn">Pesan commit AI</span>{/if}
							{#if q.model}<span class="mono muted">{q.model}</span>{/if}
							{#if q.requests > 1}<span class="muted" title="langkah agen untuk pertanyaan yang sama">×{q.requests} request</span>{/if}
							{#if q.attached}<span class="muted"><Paperclip size={11} style="vertical-align:-1px" /> lampiran</span>{/if}
							<span class="grow"></span>
							{#if q.source !== 'chat' && q.log_id}
								<button class="btn ghost sm" onclick={() => (openLog = String(q.log_id))}>Isi</button>
							{:else if q.conversation_id}
								<button class="btn ghost sm" onclick={() => viewConv({ id: q.conversation_id })}>Buka</button>
							{/if}
						</div>
						<div class="qtext" class:clamp={!qOpen[i]}>{q.question}</div>
						{#if q.question.length > 320 || q.question.split('\n').length > 5}
							<button class="linkbtn small" onclick={() => (qOpen[i] = !qOpen[i])}>{qOpen[i] ? 'ringkas' : 'selengkapnya'}</button>
						{/if}
					</li>
				{:else}
					<li class="muted small">Belum ada pertanyaan yang tercatat.</li>
				{/each}
			</ul>
			{#if qFiltered.length > qShown}
				<button class="btn ghost sm" style="margin-top:8px" onclick={() => (qShown += 30)}>Tampilkan lebih banyak ({qFiltered.length - qShown} lagi)</button>
			{/if}
		{/if}
	</div>

	<div class="card" style="margin-top:14px">
		<h2>Per model</h2>
		<div class="table-wrap">
			<table>
				<thead><tr><th>{t('model')}</th><th>{t('provider')}</th><th>{t('requests')}</th><th>{t('errors')}</th><th>{t('tokens')} in/out</th><th>{t('cost')}</th><th>Rata-rata {t('latency')}</th></tr></thead>
				<tbody>
					{#each us.per_model as m (m.model)}
						<tr>
							<td class="mono">{m.model}</td>
							<td>{m.provider_name}</td>
							<td>{fmtNum(m.requests)}</td>
							<td>{#if m.errors > 0}<span class="badge err">{m.errors}</span>{:else}0{/if}</td>
							<td>{fmtNum(m.tokens_in)} / {fmtNum(m.tokens_out)}</td>
							<td>{fmtCost(m.cost_usd)}</td>
							<td>{Math.round(m.avg_latency_ms)} ms</td>
						</tr>
					{:else}
						<tr><td colspan="7" class="muted">{t('no_data')}</td></tr>
					{/each}
				</tbody>
			</table>
		</div>
	</div>

	<div class="card" style="margin-top:14px">
		<h2>Per API key</h2>
		<div class="table-wrap">
			<table>
				<thead><tr><th>{t('api_key')}</th><th>{t('requests')}</th><th>{t('errors')}</th><th>{t('tokens')} in/out</th><th>{t('cost')}</th><th>Terakhir dipakai</th></tr></thead>
				<tbody>
					{#each us.per_key as k (k.key_id)}
						<tr>
							<td>
								{#if k.prefix}<span class="mono">{k.prefix}…</span> <span class="muted small">{k.name}</span>
								{:else if k.key_id}<span class="muted">#{k.key_id} (terhapus)</span>
								{:else}<span class="muted">sesi dashboard</span>{/if}
							</td>
							<td>{fmtNum(k.requests)}</td>
							<td>{#if k.errors > 0}<span class="badge err">{k.errors}</span>{:else}0{/if}</td>
							<td>{fmtNum(k.tokens_in)} / {fmtNum(k.tokens_out)}</td>
							<td>{fmtCost(k.cost_usd)}</td>
							<td class="mono">{fmtTs(k.last_used)}</td>
						</tr>
					{:else}
						<tr><td colspan="6" class="muted">{t('no_data')}</td></tr>
					{/each}
				</tbody>
			</table>
		</div>
	</div>

	<div class="card" style="margin-top:14px">
		<h2><FileSearch size={16} /> Pencatatan isi request API</h2>
		<p class="muted small" style="margin:0 0 10px">
			Bila menyala, isi request &amp; jawaban lewat API key dicatat (rahasia yang dikenali disamarkan), bisa dilihat dari
			tabel log, dan dikosongkan otomatis setelah 7 hari. User melihat pemberitahuan di halaman API-nya.
		</p>
		{#if res.log_content_global}
			<div class="badge warn" style="margin-bottom:10px">Saklar global menyala — isi semua request API sedang dicatat.</div>
		{/if}
		<label class="switch-row">
			<input type="checkbox" checked={res.log_content} disabled={toggling === 'user'}
				onchange={(e) => setUserLogContent(e.currentTarget.checked)} />
			<span><b>Semua API key milik user ini</b></span>
		</label>
		{#each (res.keys || []).filter((k: any) => !k.revoked_at) as k (k.id)}
			<label class="switch-row">
				<input type="checkbox" checked={k.log_content} disabled={toggling === 'key' + k.id || res.log_content}
					onchange={(e) => setKeyLogContent(k, e.currentTarget.checked)} />
				<span>Hanya key <span class="mono">{k.prefix}…</span> {k.name}</span>
				{#if res.log_content}<span class="muted small">(tercakup saklar user)</span>{/if}
			</label>
		{/each}
	</div>

	<div class="card" style="margin-top:14px">
		<h2>{t('recent_logs')} <span class="muted small">(50 terakhir)</span></h2>
		<div class="table-wrap">
			<table>
				<thead><tr><th>{t('time')}</th><th>{t('api_key')}</th><th>{t('requested')}</th><th>{t('provider')}</th><th>{t('status')}</th><th>{t('latency')}</th><th>{t('tokens')}</th><th>{t('cost')}</th><th>Isi</th></tr></thead>
				<tbody>
					{#each res.recent_logs as l (l.id)}
						<tr>
							<td class="mono">{fmtTs(l.ts)}</td>
							<td class="mono small">{keyName(l.key_id)}</td>
							<td class="mono">{l.requested_model}</td>
							<td>{l.provider_name}</td>
							<td><span class="badge {statusClass(l.status)}">{l.status}{l.error_code ? ' · ' + l.error_code : ''}</span></td>
							<td>{l.latency_ms} ms</td>
							<td>{l.tokens_in}/{l.tokens_out}</td>
							<td>{fmtCost(l.cost_usd)}</td>
							<td>
								{#if l.has_content}
									<button class="btn ghost sm" onclick={() => (openLog = l.id)} title="Lihat isi request & jawaban"><FileSearch size={13} /></button>
								{/if}
							</td>
						</tr>
					{:else}
						<tr><td colspan="9" class="muted">{t('no_data')}</td></tr>
					{/each}
				</tbody>
			</table>
		</div>
	</div>

	<div class="card" style="margin-top:14px">
		<div class="kv" style="margin-bottom:8px">
			<h2 style="margin:0"><MessagesSquare size={16} /> Riwayat chat</h2>
			{#if convs}<span class="muted small">{convs.length} percakapan</span>{/if}
			<span class="grow"></span>
			<input style="max-width:240px" bind:value={convSearch} placeholder="cari judul…" aria-label="cari judul percakapan" />
		</div>
		<p class="muted small" style="margin:0 0 10px"><ShieldAlert size={12} style="vertical-align:-2px" /> Isi chat bersifat pribadi — setiap kali dibuka tercatat di audit log.</p>
		{#if convErr}
			<span class="muted small">{convErr}</span>
		{:else if !convs}
			<span class="spinner dark"></span>
		{:else}
			<div class="table-wrap">
				<table>
					<thead><tr><th>Judul</th><th>{t('model')}</th><th>Pesan</th><th>Dibuat</th><th>Terakhir aktif</th><th></th></tr></thead>
					<tbody>
						{#each convFiltered as c (c.id)}
							<tr>
								<td>{c.title}</td>
								<td class="mono small">{c.model || '—'}</td>
								<td>{c.message_count}</td>
								<td class="mono small">{fmtTs(c.created_at)}</td>
								<td class="mono small">{fmtTs(c.updated_at)}</td>
								<td>
									<button class="btn ghost sm" onclick={() => viewConv(c)} disabled={convLoading === c.id}>
										{#if convLoading === c.id}<span class="spinner dark"></span>{/if} Buka
									</button>
								</td>
							</tr>
						{:else}
							<tr><td colspan="6" class="muted">Belum ada percakapan.</td></tr>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</div>
{/if}


{#if openConv}
	<Modal wide title={openConv.conversation.title} onclose={() => (openConv = null)}>
		<div class="muted small" style="margin-bottom:10px">
			{u?.email} · <span class="mono">{openConv.conversation.model || '—'}</span> · dibuat {fmtTs(openConv.conversation.created_at)}
		</div>
		<div class="conv">
			{#each openConv.messages as m (m.id)}
				<div class="cmsg {m.role}">
					<div class="muted small">
						<b>{m.role === 'user' ? 'User' : m.role === 'assistant' ? 'AI' : 'System'}</b>
						{#if m.model}· <span class="mono">{m.model}</span>{/if} · {fmtTs(m.created_at)}
					</div>
					{#if m.role === 'assistant'}
						<!-- md() meng-escape HTML sebelum merender markdown -->
						<div class="cbody md-render">{@html md(m.content)}</div>
					{:else}
						<div class="cbody plain">{m.content}</div>
					{/if}
				</div>
			{:else}
				<span class="muted small">Percakapan kosong.</span>
			{/each}
		</div>
	</Modal>
{/if}
{#if openLog}<LogContentModal logId={openLog} onclose={() => (openLog = null)} />{/if}

<style>
	.switch-row { display: flex; align-items: center; gap: 8px; padding: 6px 0; border-top: 1px solid var(--border); cursor: pointer; font-size: 13.5px; }
	.switch-row:first-of-type { border-top: 0; }
	.switch-row input { width: auto; margin: 0; }
	.quota { padding: 8px 0; border-top: 1px solid var(--border); }
	.quota:first-of-type { border-top: 0; }
	.qrow { display: flex; align-items: center; gap: 10px; margin-top: 6px; }
	.qlbl { width: 64px; }
	.meter { flex: 1; height: 8px; border-radius: 999px; background: var(--surface-2); overflow: hidden; }
	.fill { height: 100%; background: var(--grad-accent); }
	.fill.hot { background: var(--err); }
	.csum { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 8px; margin: 12px 0 6px; }
	.csum > div { display: flex; flex-direction: column; gap: 2px; padding: 8px 10px; border: 1px solid var(--border); border-radius: 8px; }
	.csum b { font-size: 16px; }
	.hotx { color: var(--err); }
	.pgrid { display: grid; grid-template-columns: 74px 1fr; gap: 4px 10px; margin-top: 8px; }
	.cnote { margin-top: 8px; padding-top: 8px; border-top: 1px solid var(--border); }
	.conv { max-height: 65vh; overflow: auto; display: flex; flex-direction: column; gap: 10px; }
	.cmsg { border: 1px solid var(--border); border-radius: 10px; padding: 8px 12px; }
	.cmsg.user { background: var(--surface-2); }
	.cbody { margin-top: 4px; font-size: 13.5px; overflow-wrap: anywhere; }
	.cbody.plain { white-space: pre-wrap; }
	.qlist { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; }
	.qlist li { padding: 10px 0; border-top: 1px solid var(--border); }
	.qlist li:first-child { border-top: 0; }
	.qmeta { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; margin-bottom: 4px; }
	.qtext { white-space: pre-wrap; overflow-wrap: anywhere; font-size: 13.5px; line-height: 1.55; }
	.qtext.clamp { display: -webkit-box; -webkit-line-clamp: 5; line-clamp: 5; -webkit-box-orient: vertical; overflow: hidden; }
	.linkbtn { background: none; border: 0; padding: 2px 0; color: var(--accent); cursor: pointer; }
	.qwarn { margin: 0 0 10px; padding: 6px 10px; border-radius: 8px; color: var(--warn); background: color-mix(in srgb, var(--warn) 10%, transparent); }
	.seg { display: inline-flex; border: 1px solid var(--border); border-radius: 8px; overflow: hidden; }
	.seg button { background: none; border: 0; padding: 4px 10px; font-size: 12.5px; color: var(--muted); cursor: pointer; }
	.seg button.on { background: var(--surface-2); color: var(--text); }
	.qauto { display: inline-flex; align-items: center; gap: 5px; color: var(--muted); cursor: pointer; white-space: nowrap; }
	.qday select { max-width: 340px; }
</style>

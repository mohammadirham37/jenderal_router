<script lang="ts">
	// Jatah model Cloud (irham-model-flash) untuk akun Unsoed/prabayar, dari
	// /api/me/usage → cloud. variant "full" (dashboard): sisa per pass, cara
	// kerja kuota dan langkah membeli paket di aplikasi JenderalCode.
	// variant "compact" (chat, Kelola API): satu baris sisa + ajakan membeli.
	import { Zap, ArrowUpRight, Info } from '@lucide/svelte';
	import { fmtNum } from '#lib/api.js';

	let {
		cloud,
		email = '',
		variant = 'full',
		howHref = '/dashboard#kuota'
	}: { cloud: any; email?: string; variant?: 'full' | 'compact'; howHref?: string } = $props();

	const URL_JC = 'https://code.jenderalcorp.com';
	const rupiah = (n: number) => 'Rp' + (n || 0).toLocaleString('id-ID');
	const clock = (iso: string | null | undefined) => {
		if (!iso) return '';
		const d = new Date(iso);
		const sameDay = d.toDateString() === new Date().toDateString();
		return d.toLocaleString('id-ID', sameDay ? { hour: '2-digit', minute: '2-digit' } : { weekday: 'short', hour: '2-digit', minute: '2-digit' });
	};
	const date = (iso: string | null | undefined) =>
		iso ? new Date(iso).toLocaleString('id-ID', { day: 'numeric', month: 'long', year: 'numeric', hour: '2-digit', minute: '2-digit' }) : '';

	const model = $derived((cloud?.models ?? ['irham-model-flash'])[0]);
	const plan = $derived(cloud?.plan);
	const paid = $derived(cloud?.paid);
	const passes = $derived([...(cloud?.passes ?? [])].sort((a: any, b: any) => (a.free === b.free ? 0 : a.free ? 1 : -1)));
	const perWindow = $derived(passes.reduce((s: number, p: any) => s + (p.window_hours > 0 ? p.requests_total : 0), 0));
	const left = $derived(cloud?.requests_left ?? 0);
	// waktu jatah terisi lagi: jendela paling awal yang sedang berjalan
	const nextReset = $derived(
		passes.map((p: any) => p.window_resets_at).filter(Boolean).sort()[0] as string | undefined
	);
	const pct = (p: any) => (p.requests_total > 0 ? Math.min(100, (p.requests_left / p.requests_total) * 100) : 0);
</script>

{#if cloud}
	{#if variant === 'compact'}
		<div class="cq-compact" class:empty={left === 0}>
			<Zap size={14} />
			<span>
				<b>{model}</b>: sisa <b class="mono">{fmtNum(left)}</b> dari {fmtNum(perWindow)} request per {cloud.window_hours} jam
				{#if nextReset}<span class="muted">· {left === 0 ? 'terisi lagi' : 'jendela berakhir'} {clock(nextReset)}</span>{/if}
				{#if paid}<span class="muted">· paket {paid.name} aktif</span>{/if}
			</span>
			{#if !paid && plan}
				<span class="buy">
					Butuh lebih? Tambahan <b>{fmtNum(plan.requests)} request per {plan.window_hours} jam</b> seharga <b>{rupiah(plan.price_idr)}</b>/{plan.duration_days} hari di
					<a href={URL_JC} target="_blank" rel="noopener">aplikasi JenderalCode</a>
					· <a href={howHref}>cara beli</a>
				</span>
			{/if}
		</div>
	{:else}
		<div class="card cq" id="kuota">
			<div class="card-head">
				<h2><Zap size={15} /> Kuota {model}</h2>
				<span class="badge info">per {cloud.window_hours} jam</span>
			</div>

			<div class="cq-grid">
				{#each passes as p (p.name + p.free)}
					<div class="pbox" class:hot={p.requests_left === 0}>
						<div class="kv small">
							<strong>{p.free ? 'Gratis' : `Paket ${p.name}`}</strong>
							<span class="muted">{fmtNum(p.requests_total)} request / {p.window_hours} jam</span>
						</div>
						<div class="qrow small">
							<div class="meter"><div class="fill" class:warn={pct(p) <= 20 && pct(p) > 0} class:full={pct(p) === 0} style="width:{pct(p)}%"></div></div>
							<span class="mono">sisa {fmtNum(p.requests_left)}</span>
						</div>
						<div class="muted small sub">
							{#if p.window_resets_at}
								{p.requests_left === 0 ? 'Habis — terisi penuh lagi' : 'Jendela 5 jam ini berakhir'} {clock(p.window_resets_at)}
							{:else}
								Belum dipakai — jendela 5 jam dimulai saat request pertama
							{/if}
							{#if !p.free && p.expires_at}<br />Paket berlaku sampai {date(p.expires_at)}{/if}
						</div>
					</div>
				{/each}
			</div>

			<div class="how">
				<div class="how-h"><Info size={14} /> Cara kerja kuota</div>
				<ul>
					<li>
						<b>Gratis {fmtNum(cloud.free_requests)} request setiap {cloud.window_hours} jam</b> untuk <span class="mono">{model}</span>.
						Hitungan {cloud.window_hours} jam dimulai dari request pertama Anda; setelah {cloud.window_hours} jam jatah kembali penuh.
					</li>
					{#if plan}
						<li>
							Beli paket <b>{plan.name}</b> ({rupiah(plan.price_idr)}/{plan.duration_days} hari) untuk tambahan
							<b>{fmtNum(plan.requests)} request setiap {plan.window_hours} jam</b>. Jatah gratis dan paket dijumlahkan:
							total <b>{fmtNum(cloud.free_requests + plan.requests)} request per {cloud.window_hours} jam</b>
							({fmtNum(cloud.free_requests)} gratis + {fmtNum(plan.requests)} paket).
						</li>
					{/if}
					<li>
						Satu jatah untuk semua jalur: <b>Chat</b> di sini, <b>API key</b> (Kelola API), dan <b>aplikasi JenderalCode</b> memakai jatah yang sama.
					</li>
					{#if paid}
						<li>Paket <b>{paid.name}</b> dipakai lebih dulu, lalu jatah gratis. Total saat ini <b>{fmtNum(perWindow)} request per {cloud.window_hours} jam</b>.</li>
					{/if}
					<li>Request yang gagal karena server tidak dihitung.</li>
					{#if cloud.other_models_use_quota}
						<li>Model lain (selain <span class="mono">{model}</span>) memakai <b>kuota per 5 jam</b> di kartu "Kuota model lain".</li>
					{/if}
				</ul>
			</div>

			{#if plan}
				<div class="buybox" class:active={!!paid}>
					{#if paid}
						<p>
							<b>Paket {paid.name} aktif</b> sampai {date(paid.expires_at)}. Paket baru bisa dibeli lagi setelah paket ini berakhir.
						</p>
					{:else}
						<p class="lead">
							<b>Butuh lebih banyak?</b> Paket <b>{plan.name}</b> — <b>{rupiah(plan.price_idr)}</b>: tambahan
							<b>{fmtNum(plan.requests)} request per {plan.window_hours} jam</b> selama {plan.duration_days} hari, khusus
							<span class="mono">{(plan.models ?? [model]).join(', ')}</span>. Jatah gratis tetap berlaku, jadi total
							{fmtNum(cloud.free_requests + plan.requests)} request per {plan.window_hours} jam.
						</p>
						<ol>
							<li>Unduh <a href={URL_JC} target="_blank" rel="noopener">JenderalCode Desktop <ArrowUpRight size={12} /></a> (Windows, macOS, Linux) — gratis.</li>
							<li>Buka aplikasinya, lalu <b>Masuk dengan Google</b> memakai email yang sama{#if email}: <span class="mono">{email}</span>{/if}.</li>
							<li>Buka <b>Settings → JenderalCode Cloud</b>, pilih paket <b>{plan.name}</b>, klik <b>Buy with QRIS</b>.</li>
							<li>Scan QR dengan m-banking atau e-wallet (GoPay, OVO, DANA, ShopeePay…). Paket aktif otomatis beberapa detik setelah bayar, dan langsung berlaku di Chat, API, dan aplikasi.</li>
						</ol>
						<p class="muted small">Pembayaran hanya lewat aplikasi JenderalCode. Satu paket aktif dalam satu waktu.</p>
					{/if}
				</div>
			{/if}
		</div>
	{/if}
{/if}

<style>
	.cq { margin-top: 14px; }
	.cq-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 12px; }
	.pbox { border: 1px solid var(--border); border-radius: 12px; padding: 10px 12px; }
	.pbox.hot { border-color: color-mix(in srgb, var(--err) 50%, var(--border)); }
	.kv { display: flex; gap: 8px; align-items: baseline; flex-wrap: wrap; }
	.qrow { display: flex; align-items: center; gap: 10px; margin-top: 8px; }
	.meter { flex: 1; height: 8px; border-radius: 999px; background: var(--surface-2); overflow: hidden; }
	.fill { height: 100%; background: var(--grad-accent); }
	.fill.warn { background: var(--warn); }
	.fill.full { background: var(--err); }
	.sub { margin-top: 8px; line-height: 1.5; }
	.how { margin-top: 14px; }
	.how-h { display: flex; align-items: center; gap: 6px; font-weight: 600; font-size: 13px; }
	.how ul, .buybox ol { margin: 6px 0 0; padding-left: 20px; font-size: 13px; line-height: 1.6; }
	.buybox { margin-top: 14px; border: 1px dashed color-mix(in srgb, var(--accent) 45%, var(--border)); border-radius: 12px; padding: 12px 14px; }
	.buybox.active { border-style: solid; border-color: var(--border); }
	.buybox p { margin: 0; font-size: 13px; line-height: 1.6; }
	.buybox .lead { margin-bottom: 4px; }
	.buybox .small { margin-top: 8px; }
	.buybox a { display: inline-flex; align-items: center; gap: 2px; }
	.cq-compact {
		display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; font-size: 12.5px;
		border: 1px solid var(--border); border-radius: 10px; padding: 8px 12px; background: var(--surface);
	}
	.cq-compact.empty { border-color: color-mix(in srgb, var(--err) 50%, var(--border)); }
	.cq-compact .buy { flex-basis: 100%; color: var(--muted); }
	.mono { font-family: var(--font-mono, ui-monospace, monospace); }
</style>

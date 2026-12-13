<script lang="ts">
	// Jatah model Cloud (jenderal-model-flash) untuk akun Unsoed/prabayar, dari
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

	const model = $derived((cloud?.models ?? ['jenderal-model-flash'])[0]);
	const plan = $derived(cloud?.plan);
	const paid = $derived(cloud?.paid);
	const passes = $derived([...(cloud?.passes ?? [])].sort((a: any, b: any) => (a.free === b.free ? 0 : a.free ? 1 : -1)));
	const perWindow = $derived(passes.reduce((s: number, p: any) => s + (p.window_hours > 0 ? p.requests_total : 0), 0));
	const left = $derived(cloud?.requests_left ?? 0);
	// waktu jatah terisi lagi: jendela paling awal yang sedang berjalan
	const nextReset = $derived(
		passes.map((p: any) => p.window_resets_at).filter(Boolean).sort()[0] as string | undefined
	);
	// pola QR palsu untuk ilustrasi (bukan QR yang bisa dipindai)
	const QR: boolean[] = Array.from({ length: 21 * 21 }, (_, k) => {
		const x = k % 21, y = Math.floor(k / 21);
		const finder = (fx: number, fy: number) => {
			const dx = x - fx, dy = y - fy;
			if (dx < 0 || dy < 0 || dx > 6 || dy > 6) return null;
			return dx === 0 || dy === 0 || dx === 6 || dy === 6 || (dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4);
		};
		const f = finder(0, 0) ?? finder(14, 0) ?? finder(0, 14);
		if (f !== null) return f;
		if ((x === 7 && y < 8) || (y === 7 && x < 8) || (x === 13 && y < 8) || (y === 7 && x > 12) || (y === 13 && x < 8) || (x === 7 && y > 12)) return false;
		return ((x * 7 + y * 13 + x * y) % 5) < 2;
	});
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
						<p class="muted small">Paket hanya bisa dibeli dari aplikasi <b>JenderalCode Desktop</b> (bukan dari website ini). Caranya:</p>
						<div class="steps">
							<div class="step">
								<div class="mock" aria-hidden="true">
									<span class="tag">ilustrasi</span>
									<div class="win"><i></i><i></i><i></i><span>code.jenderalcorp.com</span></div>
									<div class="mbody center">
										<div class="mtitle">JenderalCode Desktop</div>
										<div class="mbtn solid">⬇ Download</div>
										<div class="mrow"><span class="mchip">Windows</span><span class="mchip">macOS</span><span class="mchip">Linux</span></div>
									</div>
								</div>
								<div class="stxt">
									<b><span class="num">1</span> Unduh &amp; pasang aplikasi</b>
									<p>Buka <a href={URL_JC} target="_blank" rel="noopener">code.jenderalcorp.com <ArrowUpRight size={12} /></a>, klik <b>Download</b> sesuai komputer Anda (Windows, macOS, Linux), lalu pasang. Gratis.</p>
								</div>
							</div>
							<div class="step">
								<div class="mock" aria-hidden="true">
									<span class="tag">ilustrasi</span>
									<div class="win"><i></i><i></i><i></i><span>JenderalCode</span></div>
									<div class="mbody center">
										<div class="mlabel">JENDERALCODE CLOUD AI</div>
										<div class="mbtn solid hl"><span class="g">G</span> Sign in with Google</div>
										<div class="mfaint">{email || 'nama@email.com'}</div>
									</div>
								</div>
								<div class="stxt">
									<b><span class="num">2</span> Masuk dengan Google</b>
									<p>Buka aplikasinya, klik <b>Sign in with Google</b>. Browser akan terbuka; pilih akun{#if email} <span class="mono">{email}</span>{/if} (harus email yang <b>sama</b> dengan akun ini), lalu kembali ke aplikasi.</p>
								</div>
							</div>
							<div class="step">
								<div class="mock" aria-hidden="true">
									<span class="tag">ilustrasi</span>
									<div class="win"><i></i><i></i><i></i><span>JenderalCode</span></div>
									<div class="mbody split">
										<div class="mside"><span>Projects</span><span>Providers</span><span>Agents</span><span class="on">Settings</span></div>
										<div class="mplan">
											<div class="mlabel">PLANS</div>
											<div class="mcard">
												<div class="mrow sb"><b>{plan.name}</b><span class="mono">{rupiah(plan.price_idr)}</span></div>
												<div class="mfaint">{fmtNum(plan.requests)} request per {plan.window_hours} jam</div>
												<div class="mbtn solid hl">▦ Buy with QRIS</div>
											</div>
										</div>
									</div>
								</div>
								<div class="stxt">
									<b><span class="num">3</span> Pilih paket</b>
									<p>Klik <b>Settings</b> di menu kiri, gulir ke bagian <b>JenderalCode Cloud AI</b> (atau klik lencana <b>Cloud</b> di bilah atas proyek). Di kotak <b>Plans</b>, pada paket <b>{plan.name}</b> klik <b>Buy with QRIS</b>.</p>
								</div>
							</div>
							<div class="step">
								<div class="mock" aria-hidden="true">
									<span class="tag">ilustrasi</span>
									<div class="win"><i></i><i></i><i></i><span>Pay with QRIS</span></div>
									<div class="mbody center">
										<div class="qr">{#each QR as on}<i class:on></i>{/each}</div>
										<div class="mono mprice">{rupiah(plan.price_idr)}</div>
										<div class="mfaint">Waiting for payment…</div>
									</div>
								</div>
								<div class="stxt">
									<b><span class="num">4</span> Scan &amp; bayar</b>
									<p>Scan QR yang muncul dengan m-banking atau e-wallet (GoPay, OVO, DANA, ShopeePay…). Biarkan jendela tetap terbuka: beberapa detik setelah bayar paket langsung aktif di Chat, API, dan aplikasi. Jendela terlanjur ditutup? Klik <b>Pay</b> pada pesanan yang masih menunggu.</p>
								</div>
							</div>
						</div>
						<p class="total">Hasilnya: <b>{fmtNum(cloud.free_requests)}</b> gratis + <b>{fmtNum(plan.requests)}</b> paket = <b>{fmtNum(cloud.free_requests + plan.requests)} request setiap {plan.window_hours} jam</b>, selama {plan.duration_days} hari.</p>
						<p class="muted small">Satu paket aktif dalam satu waktu. Gambar di atas hanya ilustrasi; tampilan aplikasi bisa sedikit berbeda.</p>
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
	.how ul { margin: 6px 0 0; padding-left: 20px; font-size: 13px; line-height: 1.6; }
	.buybox { margin-top: 14px; border: 1px dashed color-mix(in srgb, var(--accent) 45%, var(--border)); border-radius: 12px; padding: 12px 14px; }
	.buybox.active { border-style: solid; border-color: var(--border); }
	.buybox p { margin: 0; font-size: 13px; line-height: 1.6; }
	.buybox .lead { margin-bottom: 4px; }
	.buybox .small { margin-top: 8px; }
	.buybox a { display: inline-flex; align-items: center; gap: 2px; }
	.buybox .total { margin-top: 10px; padding: 8px 10px; border-radius: 8px; background: var(--surface-2); }
	.steps { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; margin-top: 10px; }
	.step { display: flex; flex-direction: column; border: 1px solid var(--border); border-radius: 12px; overflow: hidden; background: var(--surface); }
	.stxt { padding: 10px 12px 12px; font-size: 13px; line-height: 1.55; }
	.stxt p { margin-top: 4px !important; }
	.num { display: inline-grid; place-items: center; width: 20px; height: 20px; margin-right: 6px; border-radius: 999px; background: var(--accent); color: #fff; font-size: 11.5px; }
	/* mock-up layar aplikasi desktop (warna aplikasi JenderalCode, sengaja tetap gelap) */
	.mock { position: relative; background: #0f1311; color: #dfe7e3; font-size: 10.5px; border-bottom: 1px solid var(--border); }
	.tag { position: absolute; right: 6px; bottom: 6px; font-size: 9.5px; letter-spacing: .04em; text-transform: uppercase; color: #7d8a84; border: 1px solid #2a332f; border-radius: 4px; padding: 0 4px; }
	.win { display: flex; align-items: center; gap: 4px; padding: 5px 8px; background: #171c1a; border-bottom: 1px solid #242b28; }
	.win i { width: 7px; height: 7px; border-radius: 50%; background: #3a4440; }
	.win span { margin-left: 6px; color: #7d8a84; font-family: var(--mono); font-size: 9.5px; }
	.mbody { height: 132px; padding: 10px; box-sizing: border-box; }
	.mbody.center { display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 7px; }
	.mbody.split { display: flex; gap: 8px; padding: 8px; }
	.mtitle { font-weight: 700; font-size: 12.5px; }
	.mlabel { font-family: var(--mono); font-size: 9px; letter-spacing: .12em; color: #8a9790; }
	.mbtn { display: inline-flex; align-items: center; justify-content: center; gap: 5px; padding: 4px 10px; border-radius: 5px; border: 1px solid #2f3a35; font-weight: 600; }
	.mbtn.solid { background: #5ec4a8; color: #0b1512; border-color: #5ec4a8; }
	.mbtn.hl { box-shadow: 0 0 0 2px #0f1311, 0 0 0 4px #fbbf24; }
	.g { display: inline-grid; place-items: center; width: 13px; height: 13px; border-radius: 50%; background: #fff; color: #4285f4; font-size: 9px; font-weight: 800; }
	.mrow { display: flex; gap: 5px; align-items: center; }
	.mrow.sb { justify-content: space-between; }
	.mchip { border: 1px solid #2f3a35; border-radius: 4px; padding: 1px 5px; color: #a9b5af; }
	.mfaint { color: #8a9790; }
	.mside { display: flex; flex-direction: column; gap: 3px; width: 64px; flex: none; color: #8a9790; }
	.mside span { padding: 2px 4px; border-radius: 4px; }
	.mside .on { background: #1d2a25; color: #5ec4a8; }
	.mplan { flex: 1; display: flex; flex-direction: column; gap: 5px; min-width: 0; }
	.mcard { display: flex; flex-direction: column; gap: 4px; border: 1px solid #2a332f; border-radius: 6px; padding: 6px; }
	.mcard .mbtn { width: 100%; box-sizing: border-box; }
	.qr { display: grid; grid-template-columns: repeat(21, 3px); gap: 0; padding: 5px; background: #fff; border-radius: 3px; }
	.qr i { width: 3px; height: 3px; }
	.qr i.on { background: #111; }
	.mprice { font-weight: 700; font-size: 12px; }
	.cq-compact {
		display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; font-size: 12.5px;
		border: 1px solid var(--border); border-radius: 10px; padding: 8px 12px; background: var(--surface);
	}
	.cq-compact.empty { border-color: color-mix(in srgb, var(--err) 50%, var(--border)); }
	.cq-compact .buy { flex-basis: 100%; color: var(--muted); }
	.mono { font-family: var(--font-mono, ui-monospace, monospace); }
</style>

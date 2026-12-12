/**
 * Scale: a desk balance for a deposit. Settlement pan left, owned Account
 * right (Owner plug on the rim), Entry stack at the fulcrum, four shut scaffold
 * crates on the far edge. Pointer picks a pan or the stack; slider is weight.
 * Both pans drop together; the chosen part lifts. Read-out names the side.
 */
const {
  Cam, facing, fit, prism, proj, rings, unproj, spring, stepS, tween, tset, tval, tdone,
  circ, ringAt, poly, open, run, mk, pointer, put, register, disposer, solid, reflect,
} = HL;

const DROP = 10, DESK_Z = 6, LIFT = 11;
const LX = 28, RX = 102, CX = 65, PY = 42;
const PR = 16, ZPAN = DESK_Z + 12;

function mount({ stage, svg, read }, value) {
  const bag = disposer();
  let amt = value;
  const drop = spring(amt / 100 * DROP);
  const tip = tween(0), liftC = tween(0); // tip +: Settlement up / Account down

  const C = Cam(45, 0.5, 1.72);
  fit(C, [
    [-28, -38, 0], [148, 88, 0], [148, -38, 0], [-28, 88, 0],
    [LX, PY, ZPAN + LIFT], [RX, PY, ZPAN + DROP + LIFT],
    [LX, PY, ZPAN - LIFT - DROP], [RX, PY, ZPAN - LIFT],
  ], 200, 166);
  const P = proj(C), front = facing(C);
  const g = mk("g", {}, svg);

  for (let i = 0; i < 4; i++) {
    const x0 = -18 + i * 36, y0 = -32, [r, inn] = rings(x0, y0, x0 + 22, y0 + 18, 2.4, 0.8);
    const el = solid(g);
    put(el, prism(P, front, r, inn, 0, 14));
    el.sil.classList.add("lo");
    mk("path", { d: open(ringAt(P, run(r, front), 11)), class: "nf lo" }, el.g);
    for (let k = 0; k < 3; k++) {
      const d = mk("circle", { r: 1.1, class: "dot off" }, el.g);
      const pt = P(x0 + 6 + k * 5, y0 + 9, 14);
      d.setAttribute("cx", pt[0]); d.setAttribute("cy", pt[1]);
    }
  }

  const [dr, di] = rings(-8, 8, 138, 78, 6, 1.6);
  reflect(svg, g, P, front, dr, 0, 10);
  put(solid(g), prism(P, front, dr, di, 0, DESK_Z));

  const [fr, fi] = rings(CX - 5, PY - 5, CX + 5, PY + 5, 2, 0.7);
  put(solid(g), prism(P, front, fr, fi, DESK_Z, DESK_Z + 18));

  const beam = mk("path", { class: "sil" }, g);
  const beamLo = mk("path", { class: "nf lo" }, g);

  const panRings = (cx) => {
    const o = circ(PR, 16).map((q) => ({ u: cx + q.u, v: PY + q.v, nu: q.nu, nv: q.nv }));
    const n = circ(PR - 1.4, 16).map((q) => ({ u: cx + q.u, v: PY + q.v, nu: q.nu, nv: q.nv }));
    return [o, n];
  };
  const [lo, li] = panRings(LX), [ro, ri] = panRings(RX);
  const left = solid(g), right = solid(g), plug = solid(g);
  const [plr, pli] = rings(RX + PR - 5, PY - 3, RX + PR + 3, PY + 3, 1.2, 0.5);

  const stack = [];
  for (let i = 0; i < 3; i++) {
    const [sr, si] = rings(CX - 8, PY - 7, CX + 8, PY + 7, 2, 0.6);
    stack.push({ el: solid(g), sr, si, z0: DESK_Z + 19 + i * 2.2 });
  }

  // Weight chips on each pan — grow with amount so the slider moves ink.
  const chipL = solid(g), chipR = solid(g);
  const [clr, cli] = rings(LX - 5, PY - 5, LX + 5, PY + 5, 2, 0.6);
  const [crr, cri] = rings(RX - 5, PY - 5, RX + 5, PY + 5, 2, 0.6);

  let act = null, drawn = "";
  const caption = (a) =>
    a === "L" ? "settlement · debit" : a === "R" ? "account · owner" : a === "C" ? "posted" : "rest";

  function draw(now) {
    const d = drop.x, tp = tval(tip, now), lc = tval(liftC, now);
    const zl = ZPAN - d + tp, zr = ZPAN - d - tp;
    const key = [d, tp, lc, act].join(",");
    if (key === drawn) return;
    drawn = key;
    put(left, prism(P, front, lo, li, zl - 2.2, zl));
    put(right, prism(P, front, ro, ri, zr - 2.2, zr));
    put(plug, prism(P, front, plr, pli, zr, zr + 4));
    const ch = 1.2 + (d / DROP) * 7;
    put(chipL, prism(P, front, clr, cli, zl, zl + ch));
    put(chipR, prism(P, front, crr, cri, zr, zr + ch));
    const a = P(LX + PR - 2, PY, zl), b = P(RX - PR + 2, PY, zr);
    const a2 = P(LX + PR - 2, PY, zl - 1.5), b2 = P(RX - PR + 2, PY, zr - 1.5);
    beam.setAttribute("d", poly([a, b, b2, a2]));
    beamLo.setAttribute("d", open([a, b]));
    stack.forEach((s) => {
      const z = s.z0 - d * 0.15 + lc;
      put(s.el, prism(P, front, s.sr, s.si, z, z + 1.4));
    });
    left.sil.classList.toggle("hi", act === "L");
    chipL.sil.classList.toggle("hi", act === "L");
    right.sil.classList.toggle("hi", act === "R");
    plug.sil.classList.toggle("hi", act === "R");
    chipR.sil.classList.toggle("hi", act === "R");
    // Rest mark on the Entry stack; pointer takes the bright (rule 04).
    stack.forEach((s) => s.el.sil.classList.toggle("hi", act === "C" || act === null));
  }

  const B = register(stage, (dt, now) => {
    let m = stepS(drop, dt);
    if (!tdone(tip, now) || !tdone(liftC, now)) m = true;
    draw(now);
    return m;
  });
  bag.add(B.unregister);
  draw(performance.now());
  read.textContent = "rest";

  /** Rest-pose tops (rule 01): unproj onto each part's rest height. */
  function hit(p) {
    const parts = [
      { id: "L", x: LX, y: PY, z: ZPAN, r: PR + 5 },
      { id: "R", x: RX, y: PY, z: ZPAN, r: PR + 5 },
      { id: "C", x: CX, y: PY, z: DESK_Z + 22, r: 12 },
    ];
    let best = null, bestD = 1e9;
    for (const t of parts) {
      const [wx, wy] = unproj(C, p[0], p[1], t.z);
      const dist = Math.hypot(wx - t.x, wy - t.y);
      if (dist < t.r && dist < bestD) { bestD = dist; best = t.id; }
    }
    return best;
  }

  function setActive(a) {
    if (a === act) return;
    const now = performance.now();
    act = a;
    tset(tip, a === "L" ? LIFT : a === "R" ? -LIFT : 0, now, 0);
    tset(liftC, a === "C" ? LIFT * 1.2 : 0, now, 0);
    drawn = "";
    read.textContent = caption(a);
    B.wake();
  }

  bag.add(pointer(stage, { move: (p) => setActive(hit(p)), leave: () => setActive(null) }));
  bag.add(() => svg.replaceChildren());

  return {
    set: (v) => { amt = v; drop.t = amt / 100 * DROP; drawn = ""; B.wake(); },
    destroy: bag.dispose,
  };
}

hairline({
  name: "scale",
  means: "A deposit posts as equal debit on Settlement and credit on the Owner's Account.",
  rules: [1, 4, 5, 8, 10],
  range: [0, 50, 100],
  tour: [[140, 130], [230, 175], [185, 144], null],
  mount,
});

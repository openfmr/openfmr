// What moves on openfmr.org. Every page can be read and used without this file.
(() => {
	const calm = matchMedia("(prefers-reduced-motion: reduce)").matches;

	// A button to copy each block of commands.
	if (navigator.clipboard) for (const pre of document.querySelectorAll("pre")) {
		const box = document.createElement("div"), button = document.createElement("button");
		box.className = "code";
		button.type = "button";
		button.textContent = "Copy";
		button.addEventListener("click", async () => {
			try { await navigator.clipboard.writeText(pre.textContent); button.textContent = "Copied"; }
			catch { button.textContent = "Not copied"; }
			setTimeout(() => button.textContent = "Copy", 1600);
		});
		pre.replaceWith(box);
		box.append(pre, button);
	}

	// The line beside the steps of a request fills as you read them.
	const path = document.querySelector(".path");
	if (path) {
		const steps = [...path.children];
		const follow = () => {
			const middle = innerHeight * .55, box = path.getBoundingClientRect();
			path.style.setProperty("--done", Math.min(1, Math.max(0, (middle - box.top) / box.height)));
			for (const step of steps) step.classList.toggle("reached", step.getBoundingClientRect().top < middle);
		};
		path.classList.add("live");
		addEventListener("scroll", follow, { passive: true });
		addEventListener("resize", follow);
		follow();
	}

	// The opening: many patients, then one of them, with everything that is known about them.
	const canvas = document.querySelector(".scene canvas"), pen = canvas?.getContext("2d");
	if (!pen) return;
	const hero = canvas.closest(".hero");
	hero.classList.add("live");

	let seed = 7; // the same picture for everybody
	const random = () => (seed = seed * 16807 % 2147483647) / 2147483647;
	const between = (a, b) => a + (b - a) * random();
	const around = (radius) => {
		const a = between(0, 2 * Math.PI), up = between(-.75, .75), flat = Math.sqrt(1 - up * up);
		return [radius * flat * Math.cos(a), radius * up, radius * flat * Math.sin(a)];
	};
	const one = {
		at: [0, 0, 0], main: true,
		records: [["Encounter", -20, -200, 30], ["Observation", 158, -128, -50], ["Condition", 214, 14, 40], ["Procedure", 146, 142, -30],
			["Immunization", -8, 206, 50], ["AllergyIntolerance", -156, 134, -40], ["MedicationRequest", -216, -8, 30], ["DiagnosticReport", -150, -132, -60]]
			.map(([name, ...at]) => ({ name, at })),
		links: [[0, 1], [0, 2], [0, 6], [0, 7], [1, 7], [2, 3], [4, 0]],
	};
	const others = Array.from({ length: 150 }, () => {
		const at = [between(-2600, 2600), between(-1300, 1300), between(-700, 2600)];
		if (Math.hypot(at[0], at[1]) < 420) at[0] += at[0] < 0 ? -520 : 520;
		return { at, records: Array.from({ length: Math.round(between(3, 8)) }, () => ({ at: around(between(46, 120)) })) };
	});
	const people = [...others, one].sort((a, b) => b.at[2] - a.at[2]);

	let wide, high, focus, lens, pointer = [0, 0], eye = [0, 0], opening = calm ? 1 : 0, begun = 0, waiting = false;
	const size = () => {
		const box = canvas.getBoundingClientRect(), dots = Math.min(2, devicePixelRatio || 1);
		wide = box.width; high = box.height;
		canvas.width = wide * dots; canvas.height = high * dots;
		pen.setTransform(dots, 0, 0, dots, 0, 0);
		const beside = wide > 1140, radius = beside ? Math.min(high * .33, wide * .175) : Math.min(200, wide * .33);
		focus = beside ? [wide * .715, high * .5] : [wide * .5, high - radius * 1.55];
		lens = radius / 210 * 640;
	};
	const ease = (t) => t < .5 ? 8 * t ** 4 : 1 - (-2 * t + 2) ** 4 / 2;
	const draw = () => {
		const near = ease(opening), away = calm ? 0 : Math.min(1, scrollY / high);
		const camera = [(1 - near) * -260 + eye[0] * 34, (1 - near) * 190 + eye[1] * 22, -640 - (1 - near) * 2300 - away * 620];
		const turn = (1 - near) * 1.5 + eye[0] * .07, cos = Math.cos(turn), sin = Math.sin(turn);
		const see = ([x, y, z], [dx, dy, dz] = [0, 0, 0]) => {
			const depth = z + dz * cos - dx * sin - camera[2], k = lens / depth;
			return [focus[0] + (x + dx * cos + dz * sin - camera[0]) * k, focus[1] + (y + dy - camera[1]) * k, k, depth];
		};
		const dot = (x, y, r, color, alpha) => {
			pen.globalAlpha = alpha; pen.fillStyle = color;
			pen.beginPath(); pen.arc(x, y, r, 0, 7); pen.fill();
		};
		pen.clearRect(0, 0, wide, high);
		for (const person of people) {
			const [x, y, k, depth] = see(person.at);
			if (depth < 160 || !person.main && (x < -160 || x > wide + 160 || y < -160 || y > high + 160)) continue;
			// Whoever is not looked at steps back into the dark.
			const seen = person.main ? 1 : Math.min(.75, 900 / depth) * (1 - near * .4) * Math.min(1, (depth - 160) / 300);
			const spots = person.records.map((r) => see(person.at, r.at));
			pen.strokeStyle = "#9fd8cf"; pen.lineCap = "round";
			for (const [a, b] of person.links || []) {
				pen.globalAlpha = .22 * near; pen.lineWidth = 1.2;
				pen.beginPath(); pen.moveTo(spots[a][0], spots[a][1]); pen.lineTo(spots[b][0], spots[b][1]); pen.stroke();
			}
			for (const spot of spots) {
				pen.globalAlpha = seen * (person.main ? .7 : .32); pen.lineWidth = person.main ? 2 : 1;
				pen.beginPath(); pen.moveTo(x, y); pen.lineTo(spot[0], spot[1]); pen.stroke();
			}
			for (const spot of spots) dot(spot[0], spot[1], Math.max(1, (person.main ? 8 : 5) * spot[2]), "#d9f3ee", seen);
			if (person.main) dot(x, y, 62 * k, "#b91419", .28);
			dot(x, y, Math.max(1.6, (person.main ? 46 : 13) * k), person.main ? "#c9181e" : "#d8474b", seen);
			if (!person.main) continue;
			pen.fillStyle = "#fff"; pen.textAlign = "center"; pen.textBaseline = "middle";
			const words = Math.max(0, near * 5 - 4), small = wide > 600 ? 15 : 13;
			pen.globalAlpha = words;
			pen.font = `700 ${small + 4}px Figtree, system-ui, sans-serif`;
			pen.fillText("Patient", x, y + 1);
			pen.font = `600 ${small}px Figtree, system-ui, sans-serif`;
			spots.forEach((spot, i) => {
				const above = spot[1] < y - 20, name = person.records[i].name, half = pen.measureText(name).width / 2 + 8;
				pen.fillText(name, Math.min(wide - half, Math.max(half, spot[0])), spot[1] + (above ? -22 : 24));
			});
		}
		pen.globalAlpha = 1;
	};
	const frame = (now) => {
		waiting = false;
		if (opening < 1) { begun ||= now; opening = Math.min(1, (now - begun) / 3400); }
		eye = eye.map((v, i) => v + (pointer[i] - v) * .06);
		draw();
		if (opening < 1 || eye.some((v, i) => Math.abs(v - pointer[i]) > .004)) next();
	};
	// Nothing runs while nothing moves, or while the scene is out of sight.
	const next = () => { if (!waiting && scrollY < high) { waiting = true; requestAnimationFrame(frame); } };

	new ResizeObserver(() => { size(); draw(); next(); }).observe(canvas);
	document.fonts?.ready.then(() => next());
	if (calm) return;
	addEventListener("scroll", next, { passive: true });
	if (matchMedia("(hover: hover)").matches) hero.addEventListener("pointermove", (e) => {
		pointer = [e.clientX / innerWidth * 2 - 1, e.clientY / innerHeight * 2 - 1];
		next();
	});
})();

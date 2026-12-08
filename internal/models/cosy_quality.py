"""Оценка исходных реплик на CPU. Файлы голосов остаются на компьютере."""
import json
import math
import os
import subprocess
import sys

import numpy as np
import onnxruntime as ort
import soundfile as sf
import torch
from scipy.signal import resample_poly
from torchaudio.compliance.kaldi import fbank


class AudioInputError(Exception):
    pass


def read_audio(path):
    if not os.path.isfile(path):
        raise AudioInputError(f"Файл записи не найден: {path}")
    try:
        x, rate = sf.read(path, always_2d=True, dtype="float32", frames=2_880_000)
        if not x.size:
            raise AudioInputError(f"Пустая запись: {path}")
        peak_fraction = np.mean(np.abs(x) > .997)
        mono = x.mean(axis=1)
        g = math.gcd(rate, 16000)
        return resample_poly(mono, 16000 // g, rate // g)[:480000], peak_fraction
    except sf.LibsndfileError:
        proc = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-i", path, "-t", "30",
                               "-ac", "1", "-ar", "16000", "-f", "f32le", "-"], capture_output=True)
        if proc.returncode < 0:
            proc.check_returncode()
        if proc.returncode or not proc.stdout:
            reason = proc.stderr.decode(errors="replace").strip().splitlines()
            raise AudioInputError(f"Не удалось прочитать {path}: {reason[-1] if reason else 'нет звука'}") from None
        y = np.frombuffer(proc.stdout, dtype="<f4")
        return y, np.mean(np.abs(y) > .997)


def vector(y):
    f = fbank(torch.from_numpy(y.copy()).view(1, -1), num_mel_bins=80, dither=0, sample_frequency=16000)
    y = speaker.run(None, {speaker.get_inputs()[0].name: (f - f.mean(dim=0)).numpy()[None]})[0].flatten()
    return y / max(np.linalg.norm(y), 1e-12)


def analyze(row):
    y, clipped = read_audio(row["audio"])
    if len(y) < 11200 or clipped > .001 or not np.isfinite(y).all():
        return None
    frames = y[:len(y) // 320 * 320].reshape(-1, 320)
    db = 10 * np.log10(1e-12 + np.mean(frames ** 2, axis=1))
    low, high = np.percentile(db, [15, 85])
    if high < -43 or high - low < 12:
        return None
    scores = quality.run(None, {"input_1": np.resize(y, 144160)[None]})[0].flatten()
    sig, bak, overall = [float(np.polyval(p, v)) for p, v in zip(polynomials, scores)]
    if sig < 3 or bak < 3.28 or overall < 2.70:
        return None
    v = vector(y)
    parts = []
    if row["cinema"] and len(y) > 52000:
        n = int(.61 * len(y))
        parts = [vector(y[:n]), vector(y[-n:])]
    return (row, v, parts, sig, bak, overall)


def rank(rows, reference, rivals):
    anchors = [v for row, v, _, _, _, _ in rows if not row["cinema"] and v @ reference >= .45]
    centroid = np.median(anchors, axis=0) if len(anchors) >= 3 else reference
    centroid = centroid / max(np.linalg.norm(centroid), 1e-12)
    out = []
    for row, v, parts, sig, bak, overall in rows:
        voice = float(v @ centroid)
        ref = float(v @ reference)
        if ref < .33 or voice < .53 or any(part @ centroid < .51 for part in parts):
            continue
        if len(rivals) and max(ref, voice) < float(max(rivals @ v)) + .035:
            continue
        clean = sig >= 3.10 and bak >= 3.45 and overall >= 2.8
        if not clean and (ref < .43 or voice < .62):
            continue
        out.append((not clean, -voice, -overall, row["id"]))
    return [entry[-1] for entry in sorted(out)]


torch.set_num_threads(2)
config, camp, dns, output = sys.argv[1:]
with open(config, encoding="utf-8") as f:
    data = json.load(f)
opt = ort.SessionOptions()
opt.intra_op_num_threads = 2
opt.inter_op_num_threads = 1
speaker, quality = [ort.InferenceSession(p, opt, providers=["CPUExecutionProvider"]) for p in (camp, dns)]
polynomials = [[-.08397278, 1.22083953, .0052439], [-.13166888, 1.60915514, -.39604546],
               [-.06766283, 1.11546468, .04602535]]
try:
    y = read_audio(data["reference"])[0]
    if len(y) < 400 or not np.isfinite(y).all():
        raise AudioInputError("запись слишком короткая или содержит некорректные отсчёты")
except AudioInputError as exc:
    message = f"Образец голоса {data['reference']} непригоден для отбора: {exc}"
    with open(output + ".error", "w", encoding="utf-8") as f:
        f.write(message)
    sys.exit(message)
reference = vector(y)
rivals = []
for path in data.get("rivals") or []:
    try:
        y = read_audio(path)[0]
    except AudioInputError as exc:
        print(f"Пропущен дополнительный образец: {exc}", flush=True)
        continue
    if len(y) >= 12000 and np.isfinite(y).all():
        rivals.append(vector(y))
rows = []
for index, row in enumerate(data["clips"], 1):
    try:
        result = analyze(row)
    except AudioInputError as exc:
        print(f"Пропущена запись {row['id']}: {exc}", flush=True)
        continue
    if result is not None:
        rows.append(result)
    if index % 20 == 0:
        print(f"Проверка голоса и чистоты · {index}/{len(data['clips'])}", flush=True)
with open(output, "w", encoding="utf-8") as f:
    json.dump(rank(rows, reference, np.asarray(rivals)), f)

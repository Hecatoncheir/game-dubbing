"""Оценка исходных реплик на CPU. Файлы голосов остаются на компьютере."""
import hashlib
import json
import math
import os
import subprocess
import sys
from functools import lru_cache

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


@lru_cache(maxsize=2)
def session(path):
    return ort.InferenceSession(path, opt, providers=["CPUExecutionProvider"])


def vector(y):
    speaker = session(camp)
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
    scores = session(dns).run(None, {"input_1": np.resize(y, 144160)[None]})[0].flatten()
    sig, bak, overall = [float(np.polyval(p, v)) for p, v in zip(polynomials, scores)]
    if sig < 3 or bak < 3.28 or overall < 2.70:
        return None
    v = vector(y)
    parts = []
    if row["cinema"] and len(y) > 52000:
        n = int(.61 * len(y))
        parts = [vector(y[:n]), vector(y[-n:])]
    return [v.tolist(), [part.tolist() for part in parts], sig, bak, overall]


def audio_digest(path):
    if not os.path.isfile(path):
        raise AudioInputError(f"Файл записи не найден: {path}")
    known = hashes.get(path)
    if known:
        return known
    with open(path, "rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def reference_features(path):
    y = read_audio(path)[0]
    if len(y) < 400 or not np.isfinite(y).all():
        return None
    return [len(y), vector(y).tolist() if len(y) >= 12000 else None]


def reference_vector(path, min_samples):
    sha = audio_digest(path)
    result = cache.get(sha, "reference", lambda: reference_features(path))
    if result is None or result[0] < min_samples:
        return None
    embedding = result[1]
    if embedding is None:
        embedding = cache.get(sha, "short-reference", lambda: vector(read_audio(path)[0]).tolist())
    return np.asarray(embedding, dtype=np.float32)


def clip_features(row):
    kind = "cinema" if row["cinema"] else "clip"
    result = cache.get(audio_digest(row["audio"]), kind, lambda: analyze(row))
    if result is None:
        return None
    v, parts, sig, bak, overall = result
    return (row, np.asarray(v, dtype=np.float32), [np.asarray(p, dtype=np.float32) for p in parts],
            sig, bak, overall)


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
config, camp, dns, output, cache_path = sys.argv[1:]
with open(config, encoding="utf-8") as f:
    data = json.load(f)
hashes = data.get("hashes", {})
cache = AudioAnalysisCache(cache_path)
opt = ort.SessionOptions()
opt.intra_op_num_threads = 2
opt.inter_op_num_threads = 1
polynomials = [[-.08397278, 1.22083953, .0052439], [-.13166888, 1.60915514, -.39604546],
               [-.06766283, 1.11546468, .04602535]]
try:
    reference = reference_vector(data["reference"], 400)
    if reference is None:
        raise AudioInputError("запись слишком короткая или содержит некорректные отсчёты")
except AudioInputError as exc:
    message = f"Образец голоса {data['reference']} непригоден для отбора: {exc}"
    with open(output + ".error", "w", encoding="utf-8") as f:
        f.write(message)
    sys.exit(message)
rivals = []
for path in data.get("rivals") or []:
    try:
        rival = reference_vector(path, 12000)
    except AudioInputError as exc:
        print(f"Пропущен дополнительный образец: {exc}", flush=True)
        continue
    if rival is not None:
        rivals.append(rival)
ref_hits, ref_computed = cache.hits, cache.computed
print(f"Образцы голосов · из кэша {ref_hits} · вычислено {ref_computed}", flush=True)
rows = []
for index, row in enumerate(data["clips"], 1):
    try:
        result = clip_features(row)
        if result is not None:
            rows.append(result)
    except AudioInputError as exc:
        print(f"Пропущена запись {row['id']}: {exc}", flush=True)
    if index % 20 == 0 or index == len(data["clips"]):
        print(f"Проверка голоса и чистоты · {index}/{len(data['clips'])} · из кэша {cache.hits - ref_hits}"
              f" · вычислено {cache.computed - ref_computed}", flush=True)
with open(output, "w", encoding="utf-8") as f:
    json.dump(rank(rows, reference, np.asarray(rivals)), f)
cache.db.close()

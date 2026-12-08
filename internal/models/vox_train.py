from contextlib import nullcontext
from importlib.util import module_from_spec, spec_from_file_location

from scipy.signal import resample_poly
from torch.nn.utils.rnn import pad_sequence
import voxcpm
from voxcpm.model.utils import mask_multichar_chinese_tokens


def encode(rows):
    # Загружаем упаковщик отдельно. Общий модуль обучения также импортирует
    # средства распределённого обучения, которые этому обработчику не нужны.
    spec = spec_from_file_location("vox_packer", Path(voxcpm.__file__).parent / "training/packers.py")
    module = module_from_spec(spec)
    spec.loader.exec_module(module)
    tokenizer = mask_multichar_chinese_tokens(LlamaTokenizerFast.from_pretrained(weights))
    packer = module.AudioFeatureProcessingPacker(1, config.max_length, config.patch_size, config.feat_dim, audio_vae())
    features = []
    with torch.inference_mode():
        for i, row in enumerate(rows, 1):
            audio, rate = sf.read(row["audio"], dtype="float32", always_2d=True)
            divisor = math.gcd(rate, 16000)
            signal = resample_poly(audio.mean(axis=1), 16000 // divisor, rate // divisor)
            tokens = torch.tensor(tokenizer(row["text"]), dtype=torch.int32, device=device)
            packed = packer.process_tts_data(torch.from_numpy(signal).to(device), tokens)
            features.append(tuple(value.cpu() for value in packed[:6]))
            if i % 25 == 0 or i == len(rows):
                print(f"Кодирование образцов · {i}/{len(rows)}", flush=True)
    return features


def with_reference(target, reference):
    audio = reference[1][reference[3].bool()]
    zeros = torch.zeros(len(audio) + 2, dtype=torch.int32)
    tokens = zeros.clone()
    tokens[0], tokens[-1] = 103, 104
    text_mask = zeros.clone()
    text_mask[0] = text_mask[-1] = 1
    zero_frame = torch.zeros_like(audio[:1])
    prefix = (tokens, torch.cat([zero_frame, audio, zero_frame]), text_mask, 1 - text_mask, zeros, zeros)
    return tuple(torch.cat([pre, value]) for pre, value in zip(prefix, target))


def batches(features, indices, training, epoch):
    def pack(i):
        rng = random.Random(epoch * 999983 + i + 6199)
        if epoch and rng.random() < .5:
            return features[i]
        ref = rng.choice(training)
        while ref == i:
            ref = rng.choice(training)
        return with_reference(features[i], features[ref])

    items = [pack(i) for i in indices]
    if epoch:
        random.Random(831 + epoch).shuffle(items)
        for start in range(0, len(items), 48):
            items[start:start+48] = sorted(items[start:start+48], key=lambda value: len(value[0]))
    fields = ("text_tokens", "audio_feats", "text_mask", "audio_mask", "loss_mask", "labels")

    def batch(group):
        data = {k: pad_sequence(values, batch_first=True) for k, values in zip(fields, zip(*group))}
        data["position_ids"] = torch.arange(data["text_tokens"].size(1))[None, :]
        return data, len(group)

    group = []
    longest = 0
    for target in items:
        length = len(target[0])
        if group and (len(group) >= 4 or max(longest, length) * (len(group) + 1) > 145):
            yield batch(group)
            group, longest = [], 0
        group.append(target)
        longest = max(longest, length)
    if group:
        yield batch(group)


def loss(model, data, progress):
    precision = torch.autocast(device, dtype=model._dtype()) if model._dtype() != torch.float32 else nullcontext()
    with precision:
        result = model(**data, progress=progress)
    return result["loss/diff"].float() + result["loss/stop"].float()


@torch.no_grad()
def evaluate(model, features, training, validation):
    model.eval()
    total = 0.
    with torch.random.fork_rng(devices=[0] if device == "cuda" else []):
        for noise in (16, 47):
            torch.manual_seed(noise)
            for data, count in batches(features, validation, training, 0):
                total += loss(model, data, 0.).item() * count
    score = total / (2 * len(validation))
    if not math.isfinite(score):
        raise ValueError("Некорректная оценка LoRA на контрольных записях")
    return score


def train(manifest, output, previous):
    configure()
    seed(124)
    rows = json.loads(Path(manifest).read_text())
    training = [i for i, row in enumerate(rows) if not row.get("validation")]
    validation = [i for i, row in enumerate(rows) if row.get("validation")]
    if len(training) < 2 or not validation:
        raise ValueError("Для обучения нужны отдельные обучающие и контрольные записи")
    features = encode(rows)
    model = voice_model()
    params = {k: v for k, v in model.named_parameters() if v.requires_grad}
    if not params or any("lora_" not in k for k in params):
        raise ValueError("Некорректный набор обучаемых весов")
    baseline = None
    if previous:
        initial = {k: v.detach().clone() for k, v in params.items()}
        select_adapter(model, previous)
        baseline = evaluate(model, features, training, validation)
        model.load_state_dict(initial, strict=False)
    optimizer = torch.optim.AdamW(params.values(), lr=1e-4, weight_decay=.01)
    best, seen, step = math.inf, 0, 0
    for epoch in range(1, 4):
        model.train()
        seed(124 + epoch)
        pending = done = 0
        optimizer.zero_grad(set_to_none=True)
        for data, count in batches(features, training, training, epoch):
            value = loss(model, data, seen / (3 * len(training)))
            if not torch.isfinite(value):
                raise ValueError("Некорректная ошибка обучения LoRA")
            (value * count).backward()
            done += count
            seen += count
            pending += count
            if pending < 8 and done != len(training):
                continue
            for param in params.values():
                if param.grad is not None:
                    param.grad.div_(pending)
            torch.nn.utils.clip_grad_norm_(params.values(), 1., error_if_nonfinite=True)
            step += 1
            progress = seen / (3 * len(training))
            optimizer.param_groups[0]["lr"] = 1e-4 * min(1., step / 15) * (.3 + .7 * (1 + math.cos(math.pi * progress)) / 2)
            optimizer.step()
            optimizer.zero_grad(set_to_none=True)
            pending = 0
        score = evaluate(model, features, training, validation)
        print(f"Проход {epoch}/3 · ошибка на {len(validation)} контрольных записях {score:.4f}", flush=True)
        if score < best:
            best = score
            save_file({k: v.detach().cpu().contiguous() for k, v in params.items()}, output)
    Path(output + ".scores.json").write_text(json.dumps({"baseline": baseline, "best": best, "validation": len(validation)}))


train(*args)

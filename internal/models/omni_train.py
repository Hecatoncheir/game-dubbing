import random

from omnivoice.data.collator import PaddingDataCollator
from omnivoice.data.processor import OmniVoiceSampleProcessor
from safetensors.torch import save_file


@torch.inference_mode()
def encode_rows(model, rows):
    items = []
    for n, row in enumerate(rows, 1):
        wave = read_audio(row["audio"], model.sampling_rate)
        inputs = model.feature_extractor(raw_audio=wave.numpy(), sampling_rate=model.sampling_rate,
                                         return_tensors="pt")
        codes = model.audio_tokenizer.encode(torch.as_tensor(inputs.input_values, device=device)).audio_codes[0]
        lang = row.get("language") or "None"
        items.append({"label": {"text": row["text"], "language_id": lang}, "audio_tokens": codes.cpu()})
        if n % 25 == 0 or n == len(rows):
            print(f"Кодирование образцов · {n}/{len(rows)}", flush=True)
    return items


@torch.inference_mode()
def score(model, validation):
    model.eval()
    return sum(model(**to_device(batch)).loss.item() for batch in validation) / len(validation)


def to_device(batch):
    return {key: value.to(device) for key, value in batch.items()}


def train(manifest, output, previous):
    configure()
    torch.manual_seed(483)
    random.seed(483)
    model = load_model()
    rows = json.loads(Path(manifest).read_text())
    items = encode_rows(model, rows)
    del model.audio_tokenizer
    processor = OmniVoiceSampleProcessor(model.text_tokenizer, model.config.num_audio_codebook,
                                         model.config.audio_mask_id, (0., .3), (.05, 1.), .1, .8, 0., 0., 0.)
    collate = PaddingDataCollator(processor, 2048)
    training = [item for row, item in zip(rows, items) if not row.get("validation")]
    held_out = [item for row, item in zip(rows, items) if row.get("validation")]
    if len(training) < 2 or not held_out:
        raise ValueError("Для LoRA OmniVoice нужны обучающие и отдельные контрольные записи")
    validation = [collate([processor(item)]) for _ in range(3) for item in held_out]
    if previous:
        previous_model = attach_adapter(model)
        load_adapter(previous_model, previous)
        baseline = score(previous_model, validation)
        model = previous_model.unload()
    else:
        baseline = score(model, validation)
    adapted = attach_adapter(model)
    params = [p for p in adapted.parameters() if p.requires_grad]
    optimizer = torch.optim.AdamW(params, lr=1e-4, weight_decay=.01)
    best = math.inf
    for epoch in range(3):
        random.shuffle(training)
        adapted.train()
        for start in range(0, len(training), 2):
            batch = collate([processor(item) for item in training[start:start + 2]])
            optimizer.zero_grad(set_to_none=True)
            adapted(**to_device(batch)).loss.backward()
            torch.nn.utils.clip_grad_norm_(params, 1., error_if_nonfinite=True)
            optimizer.step()
        current = score(adapted, validation)
        if not math.isfinite(current) or not math.isfinite(baseline):
            raise ValueError("Некорректная контрольная оценка OmniVoice")
        print(f"Проход {epoch+1}/3 · ошибка на {len(held_out)} контрольных записях {current:.4f}", flush=True)
        if current < best:
            best = current
            state = get_peft_model_state_dict(adapted, save_embedding_layers=False)
            save_file({k: v.detach().cpu().contiguous() for k, v in state.items()}, output)
    Path(output + ".scores.json").write_text(json.dumps(
        {"baseline": baseline, "best": best, "validation": len(held_out)}))


train(*args)

"""Обучение персонального адаптера поверх штатных весов Spero. База заморожена."""
import gc
import math
from dataset import TTSDataset
from peft import LoraConfig, get_peft_model, get_peft_model_state_dict, set_peft_model_state_dict
from qwen_tts import Qwen3TTSTokenizer
from safetensors.torch import save_file


@torch.no_grad()
def encode_rows(rows):
    codec = Qwen3TTSTokenizer.from_pretrained(str(base / "speech_tokenizer"), device_map=device,
                                              dtype=torch.float32)
    for index, row in enumerate(rows, 1):
        pcm, rate = sf.read(row["audio"], dtype="float32")
        row["audio_codes"] = codec.encode(pcm, sr=rate).audio_codes[0].cpu().tolist()
        if index % 25 == 0 or index == len(rows):
            print(f"Кодирование образцов Spero-1 · {index}/{len(rows)}", flush=True)


def codec_loss(talker, batch, speaker):
    text_ids, codec_ids = batch["input_ids"].unbind(-1)
    # Разметка и каналы кодека соответствуют TTSDataset из той же версии Qwen.
    with torch.no_grad():
        text = talker.model.text_embedding(text_ids)
        if hasattr(talker, "text_projection"):
            text = talker.text_projection(text)
        audio = talker.model.codec_embedding(codec_ids) * batch["codec_embedding_mask"]
        audio[:, 6] = speaker
        embedded = text * batch["text_embedding_mask"] + audio
        for i, layer in enumerate(talker.code_predictor.get_input_embeddings(), 1):
            embedded += layer(batch["codec_ids"][:, :, i]) * batch["codec_mask"].unsqueeze(-1)
    result = talker(inputs_embeds=embedded[:, :-1], attention_mask=batch["attention_mask"][:, :-1],
                    use_cache=False)
    return torch.nn.functional.cross_entropy(result.logits.flatten(0, 1).float(),
                                              batch["codec_0_labels"][:, 1:].reshape(-1))


def train(manifest, output, previous):
    configure()
    torch.manual_seed(230)
    rows = json.loads(Path(manifest).read_text())
    fitting = [i for i, row in enumerate(rows) if not row.get("validation")]
    controls = [i for i, row in enumerate(rows) if row.get("validation")]
    if not fitting or not controls:
        raise ValueError("Для обучения нужны раздельные обучающие и контрольные записи")
    voice = character_voice(previous) if previous else os.environ["SPERO_VOICE"]
    reference = rows[min(fitting, key=lambda i: abs(rows[i]["seconds"] - 4.))]["audio"]
    for row in rows:
        row["ref_audio"] = reference
    encode_rows(rows)
    gc.collect()
    if device != "cpu":
        torch.cuda.empty_cache()
    q = load_model()
    StockVoices(q).apply(voice)
    dataset = TTSDataset(rows, q.processor, q.model.config)
    # Общий образец берётся только из обучающей части. Храним на CPU компактные коды.
    features = [dataset[i] for i in range(len(rows))]
    with torch.no_grad():
        mel = features[0]["ref_mel"].to(device, dtype=q.model.dtype)
        speaker = q.model.speaker_encoder(mel).detach()
    talker = q.model.talker
    adapter = LoraConfig(r=8, lora_alpha=16, bias="none", lora_dropout=.05,
                         target_modules=r"model\.layers\.\d+\.self_attn\.(q_proj|k_proj|v_proj|o_proj)")
    learner = get_peft_model(talker, adapter)

    def loss(i):
        b = {k: v.to(device) for k, v in dataset.collate_fn([features[i]]).items()}
        return codec_loss(talker, b, speaker)

    @torch.no_grad()
    def validate():
        learner.eval()
        score = sum(loss(i).item() for i in controls) / len(controls)
        if not math.isfinite(score):
            raise ValueError("Неконечная ошибка на контрольных записях")
        return score

    if previous:
        params = load_file(previous)
        expected = get_peft_model_state_dict(learner, save_embedding_layers=False)
        if params.keys() != expected.keys():
            raise ValueError("Набор слоёв прежней LoRA Spero-1 не совпадает с текущей моделью")
        set_peft_model_state_dict(learner, params)
    baseline = validate()
    best = math.inf
    optimizer = torch.optim.AdamW((p for p in learner.parameters() if p.requires_grad), lr=3e-5)
    for epoch in range(1, 4):
        learner.train()
        random.Random(230 + epoch).shuffle(fitting)
        for i in fitting:
            optimizer.zero_grad(set_to_none=True)
            value = loss(i)
            if not torch.isfinite(value):
                raise ValueError("Неконечная ошибка обучения LoRA Spero-1")
            value.backward()
            torch.nn.utils.clip_grad_norm_(learner.parameters(), 1.)
            optimizer.step()
        score = validate()
        print(f"Проход {epoch}/3 · контроль {len(controls)} · ошибка {score:.4f} · исходная {baseline:.4f}", flush=True)
        if score < best:
            best = score
            state = get_peft_model_state_dict(learner, save_embedding_layers=False)
            save_file({k: v.detach().cpu().contiguous() for k, v in state.items()}, output,
                      metadata={"recipe": recipe, "voice": voice})
    Path(output + ".scores.json").write_text(json.dumps({"baseline": baseline, "best": best,
                                                         "validation": len(controls)}))


if mode == "train":
    train(*args)

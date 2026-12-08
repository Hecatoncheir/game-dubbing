from safetensors.torch import save_file


@torch.no_grad()
def training_features(model, text, codes, ref_text, ref_codes):
    prefix = prompt(model, text, ref_text, ref_codes)
    target = codes.to(device).long()
    tail = torch.cat((target[:1] + model.config.semantic_begin_id, target), dim=0)
    seq = torch.cat((prefix, tail[:, :-1]), dim=1)
    if seq.size(1) > model.config.max_seq_len:
        raise ValueError('Обучающий пример Fish превышает окно модели')
    # Возвращаем состояния языковой модели в тех же позициях, где она предсказывает акустические коды.
    from fish_speech.models.text2semantic.llama import BaseTransformer
    hidden = BaseTransformer.forward_generate(model, seq[None], return_all=True).hidden_states
    hidden = model.fast_project_in(hidden[0, prefix.size(1)-1:])
    # Ограничиваем расход ОЗУ для длинных реплик и корпусов из 800 записей.
    pos = torch.linspace(0, target.size(1)-1, min(64, target.size(1)), device=device).long()
    return hidden[pos].cpu(), target.T[pos].cpu()


def frame_loss(model, item):
    hidden, labels = (v.to(device) for v in item)
    prefix = model.fast_embeddings(labels[:, :-1])
    x = torch.cat((hidden[:, None], prefix), dim=1)
    n = x.size(1)
    for layer in model.fast_layers:
        x = layer(x, model.fast_freqs_cis[:n], model.causal_mask[None, None, :n, :n])
    # Семантический код выбирает замороженная медленная сеть. Ошибка нужна для остальных кодовых книг.
    logits = model.fast_output(model.fast_norm(x[:, 1:])).float()
    return F.cross_entropy(logits.flatten(0, 1), labels[:, 1:].reshape(-1))


def train(manifest, output, previous):
    configure()
    torch.manual_seed(124)
    rows = json.loads(Path(manifest).read_text())
    training = [i for i, row in enumerate(rows) if not row.get('validation')]
    validation = [i for i, row in enumerate(rows) if row.get('validation')]
    if len(training) < 2 or not validation:
        raise ValueError('Для LoRA Fish нужны обучающие и отдельные контрольные записи')
    codec = load_codec(device, dtype if device == 'cuda' else torch.float32)
    coded = []
    for i, row in enumerate(rows):
        coded.append(encode(codec, row['audio']))
        if (i+1) % 25 == 0 or i+1 == len(rows):
            print(f'Кодирование образцов · {i+1}/{len(rows)}', flush=True)
    del codec
    if device == 'cuda':
        torch.cuda.empty_cache()
    model = load_model()
    items = []
    for i, row in enumerate(rows):
        ref = training[i % len(training)]
        if ref == i:
            ref = training[(i+1) % len(training)]
        items.append(training_features(model, row['text'], coded[i], rows[ref]['text'], coded[ref]))
    params = acoustic_parameters(model)

    @torch.no_grad()
    def score():
        return sum(frame_loss(model, items[i]).item() for i in validation) / len(validation)

    initial = {k:v.detach().clone() for k,v in params.items()}
    select_adapter(model, previous)
    baseline = score()
    if previous:
        model.load_state_dict(initial, strict=False)
    for layer in model.fast_layers:
        layer.attention.wqkv.enabled = layer.attention.wo.enabled = True
    optimiser = torch.optim.AdamW(params.values(), lr=1.e-4)
    best = math.inf
    rng = np.random.default_rng(124)
    for epoch in range(3):
        rng.shuffle(training)
        for i in training:
            optimiser.zero_grad(set_to_none=True)
            loss = frame_loss(model, items[i])
            loss.backward()
            torch.nn.utils.clip_grad_norm_(params.values(), 1., error_if_nonfinite=True)
            optimiser.step()
        current = score()
        if not math.isfinite(current):
            raise ValueError('Некорректная ошибка обучения LoRA Fish')
        print(f'Проход {epoch+1}/3 · ошибка на {len(validation)} контрольных записях {current:.4f}', flush=True)
        if current >= best:
            break
        best = current
        save_file({k:v.detach().cpu().contiguous() for k,v in params.items()}, output)
    Path(output+'.scores.json').write_text(json.dumps({'baseline': baseline, 'best': best, 'validation':len(validation)}))

train(*args)

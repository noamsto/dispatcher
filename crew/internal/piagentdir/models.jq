# `_local_pi_models_json` from adapters/core/local-models.sh, verbatim: pi's
# models.json document for every localModels entry, plus the always-present
# built-in openrouter preset models. Input is the dispatcher settings object.
#
# The openrouter block carries catalog metadata only — no baseUrl/api/apiKey —
# so pi inherits those and its stored credential from the built-in provider.
# clash.jq iterates .localModels only, so this block neither trips the
# credential-clash refusal nor sends the stored credential to a local endpoint.
{providers: (((.localModels // {}) | to_entries
    | map({provider: (.key | split("/")[0]), id: (.key | sub("^[^/]*/"; "")), value})
    | group_by(.provider)
    | map({key: .[0].provider, value: {
        baseUrl: .[0].value.baseUrl,
        api: "openai-completions",
        apiKey: .[0].provider,
        models: (map({id, contextWindow: .value.contextWindow}
          + (.value | {reasoning, input, maxTokens, thinkingLevelMap, samplingParams, samplingParamsByThinkingLevel}
            + (if .thinkingFormat then {compat: {thinkingFormat}} else {} end)
            | with_entries(select(.value != null))))
          | sort_by(.id))}})
    | from_entries)
  + {openrouter: {models: [
      {id: "@preset/ds-flash", name: "DeepSeek V4.1 Flash (preset)", reasoning: true,
       input: ["text", "image"], cost: {input: 0.051, output: 0.48, cacheRead: 0.018, cacheWrite: 0},
       contextWindow: 1048576, maxTokens: 943718},
      {id: "@preset/ds-flash-1017", name: "DeepSeek V4.1 Flash 1017 (preset)", reasoning: true,
       input: ["text", "image"], cost: {input: 0.02, output: 0.2, cacheRead: 0.001, cacheWrite: 0},
       contextWindow: 1048576, maxTokens: 384000}]}})}

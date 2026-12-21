import Foundation
import FoundationModels

private struct PlanInput: Decodable {
    let system: String
    let user: String
}

private let maxStdinBytes = 128 * 1024

@available(macOS 26.0, *)
private func buildVibePlanSchema() throws -> GenerationSchema {
    let seedTrackSchema = DynamicGenerationSchema(
        name: "SeedTrack",
        properties: [
            .init(name: "artist", schema: DynamicGenerationSchema(type: String.self)),
            .init(name: "title", schema: DynamicGenerationSchema(type: String.self)),
        ]
    )
    let actionSchema = DynamicGenerationSchema(
        name: "Action",
        anyOf: ["play_now", "queue_append", "play_next", "start_radio"]
    )
    let root = DynamicGenerationSchema(
        name: "VibePlan",
        properties: [
            .init(name: "action", schema: DynamicGenerationSchema(referenceTo: "Action")),
            .init(name: "explanation", schema: DynamicGenerationSchema(type: String.self)),
            .init(name: "mood", schema: DynamicGenerationSchema(type: String.self)),
            .init(name: "energy", schema: DynamicGenerationSchema(type: Double.self)),
            .init(name: "ordered", schema: DynamicGenerationSchema(type: Bool.self)),
            .init(name: "seed_tracks", schema: DynamicGenerationSchema(arrayOf: DynamicGenerationSchema(referenceTo: "SeedTrack"), maximumElements: 6)),
            .init(name: "search_queries", schema: DynamicGenerationSchema(arrayOf: DynamicGenerationSchema(type: String.self), maximumElements: 2)),
            .init(name: "exclude_artists", schema: DynamicGenerationSchema(arrayOf: DynamicGenerationSchema(type: String.self), maximumElements: 6), isOptional: true),
        ]
    )
    return try GenerationSchema(root: root, dependencies: [seedTrackSchema, actionSchema])
}

@main
struct VibezAppleFMHelper {
    static func main() async {
        guard #available(macOS 26.0, *) else {
            fputs("unavailable: requires macOS 26 or later\n", stderr)
            exit(2)
        }

        let model = SystemLanguageModel.default
        switch model.availability {
        case .available:
            break
        case .unavailable(.deviceNotEligible):
            fputs("unavailable: device not eligible for Apple Intelligence\n", stderr)
            exit(2)
        case .unavailable(.appleIntelligenceNotEnabled):
            fputs("unavailable: Apple Intelligence is not enabled in System Settings\n", stderr)
            exit(2)
        case .unavailable(.modelNotReady):
            fputs("unavailable: on-device model assets are not ready\n", stderr)
            exit(2)
        case .unavailable(let other):
            fputs("unavailable: \(other)\n", stderr)
            exit(2)
        @unknown default:
            fputs("unavailable: unknown reason\n", stderr)
            exit(2)
        }

        if CommandLine.arguments.contains("--check") {
            print("available")
            return
        }

        let rawInput: Data
        do {
            rawInput = try FileHandle.standardInput.read(upToCount: maxStdinBytes + 1) ?? Data()
        } catch {
            fputs("error: reading stdin: \(error.localizedDescription)\n", stderr)
            exit(1)
        }
        if rawInput.count > maxStdinBytes {
            fputs("error: input exceeds \(maxStdinBytes) bytes\n", stderr)
            exit(1)
        }
        guard let req = try? JSONDecoder().decode(PlanInput.self, from: rawInput) else {
            fputs("error: invalid JSON input\n", stderr)
            exit(1)
        }

        do {
            let schema = try buildVibePlanSchema()
            let session = LanguageModelSession(model: model, tools: [], instructions: req.system)
            let response = try await session.respond(
                to: req.user,
                schema: schema,
                options: GenerationOptions(temperature: 0.4)
            )
            print(response.content.jsonString)
        } catch {
            fputs("error: \(error.localizedDescription)\n", stderr)
            exit(1)
        }
    }
}

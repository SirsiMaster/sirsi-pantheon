import XCTest
@testable import SirsiMenubar

private actor LocalThreadGate {
    private var started: CheckedContinuation<Void, Never>?
    private var reply: CheckedContinuation<Void, Never>?
    private var didStart = false
    func waitForReply() async {
        didStart = true; started?.resume(); started = nil
        await withCheckedContinuation { reply = $0 }
    }
    func waitForStart() async {
        if didStart { return }
        await withCheckedContinuation { started = $0 }
    }
    func finish() { reply?.resume(); reply = nil }
}

@MainActor
final class ThreadAskTests: XCTestCase {
    private func response(_ code: Int) -> HTTPURLResponse {
        HTTPURLResponse(url: URL(string:"http://localhost")!,statusCode:code,httpVersion:nil,headerFields:nil)!
    }
    func testThreadAskUsesSelectedLocalModelAndReportedContext() async throws {
        let engine = SirsiEngine()
        engine.threadRoster = [AgentHeartbeat(agent:"synthetic-agent",live:1,idle:0,staleN:0,freshestIdle:2,surfaces:["fixture"])]
        engine.threadsTotal = 1
        engine.threadsHasSnapshot = true
        engine.threadsReadGeneration = 7
        var posted = false
        let client = LocalApolloAsk { req in
            if req.httpMethod == "POST" {
                posted = true
                let body = try XCTUnwrap(JSONSerialization.jsonObject(with:XCTUnwrap(req.httpBody)) as? [String:Any])
                XCTAssertEqual(body["model"] as? String,"fixture/model")
                let messages = try XCTUnwrap(body["messages"] as? [[String:String]])
                XCTAssertTrue(messages.contains { ($0["content"] ?? "").contains("synthetic-agent") })
                XCTAssertTrue(messages.contains { ($0["content"] ?? "").contains("Question: what is stale?") })
                return (Data(#"{"model":"fixture/model","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"No stale threads reported."}}]}"#.utf8),self.response(200))
            }
            return (Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"fixture/model","model":"fixture/model"}]}"#.utf8),self.response(200))
        }
        let answer = await engine.askAboutThreads("what is stale?",model:"fixture/model",client:client)
        XCTAssertTrue(posted); XCTAssertEqual(answer.outcome,.answer("No stale threads reported."))
        XCTAssertEqual(answer.observationGeneration,7)
    }
    func testThreadAskFailureThrowsInsteadOfBecomingAnswer() async {
        let client = LocalApolloAsk { req in
            if req.httpMethod == "POST" { return (Data("/private/synthetic".utf8),self.response(503)) }
            return (Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"fixture/model","model":"fixture/model"}]}"#.utf8),self.response(200))
        }
        let engine = SirsiEngine(); engine.threadsHasSnapshot = true; engine.threadsReadGeneration = 9
        let result = await engine.askAboutThreads("question",model:"fixture/model",client:client)
        XCTAssertEqual(result.outcome,.failure(LocalApolloAsk.Failure.busy.message))
        XCTAssertNil(result.observationGeneration)
        XCTAssertEqual(result.requestGeneration,9)
    }

    func testActualLocalRouteRetainsCapturedGenerationAcrossRefresh() async {
        let engine = SirsiEngine()
        engine.applyThreadRead(.init(data:Data("[]".utf8),exitStatus:0,timedOut:false,launchError:nil))
        let generation = engine.threadsReadGeneration
        let gate = LocalThreadGate()
        let client = LocalApolloAsk { req in
            if req.httpMethod == "POST" {
                await gate.waitForReply()
                return (Data(#"{"model":"fixture/model","choices":[{"finish_reason":"stop","message":{"content":"4"}}]}"#.utf8),self.response(200))
            }
            return (Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"fixture/model","model":"fixture/model"}]}"#.utf8),self.response(200))
        }
        let task = Task { await engine.askAboutThreads("question",model:"fixture/model",client:client) }
        await gate.waitForStart()
        engine.applyThreadRead(.init(data:Data("[]".utf8),exitStatus:1,timedOut:false,launchError:nil))
        await gate.finish()
        let result = await task.value
        XCTAssertEqual(result.outcome,.answer("4"))
        XCTAssertEqual(result.observationGeneration,generation)
        XCTAssertEqual(result.requestGeneration,generation)
        XCTAssertTrue(ThreadsView.answerContextLabel(answerGeneration:result.requestGeneration,currentGeneration:engine.threadsReadGeneration,answerHadSnapshot:true,hasSnapshot:false)?.contains("unavailable") == true)
        let unavailable = await engine.askAboutThreads("question",model:"fixture/model",client:client)
        XCTAssertNil(unavailable.observationGeneration)
        XCTAssertEqual(unavailable.requestGeneration,engine.threadsReadGeneration)
    }

    func testLostPostNoticeSurvivesRefreshBeforeAndAfterDisplay() async {
        for refreshBeforeReply in [true, false] {
            let engine = SirsiEngine()
            let read = SirsiEngine.JSONCommandRead(data: Data("[]".utf8), exitStatus: 0, timedOut: false, launchError: nil)
            engine.applyThreadRead(read)
            let gate = LocalThreadGate()
            let client = LocalApolloAsk { req in
                if req.httpMethod == "POST" {
                    await gate.waitForReply()
                    throw LocalApolloAsk.Failure.unknownOutcome
                }
                return (Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"fixture/model","model":"fixture/model"}]}"#.utf8), self.response(200))
            }
            let task = Task { await engine.askAboutThreads("question", model: "fixture/model", client: client) }
            await gate.waitForStart()
            if refreshBeforeReply { engine.applyThreadRead(read) }
            await gate.finish()
            let result = await task.value
            XCTAssertEqual(result.outcome, .failure(LocalApolloAsk.Failure.unknownOutcome.message))
            XCTAssertNil(result.observationGeneration)
            XCTAssertEqual(ThreadsView.askNoticeText(result.outcome, requestGeneration: result.requestGeneration,
                                                       currentGeneration: engine.threadsReadGeneration),
                           LocalApolloAsk.Failure.unknownOutcome.message)
            engine.applyThreadRead(read)
            XCTAssertEqual(ThreadsView.askNoticeText(result.outcome, requestGeneration: result.requestGeneration,
                                                       currentGeneration: engine.threadsReadGeneration),
                           LocalApolloAsk.Failure.unknownOutcome.message)
        }
        XCTAssertEqual(ThreadsView.askNoticeText(.unavailable("old unavailable"), requestGeneration: 3,
                                                  currentGeneration: 4),
                       "Thread status was checked again. Ask again for the latest result.")
    }
}

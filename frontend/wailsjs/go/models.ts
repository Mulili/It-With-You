export namespace app {
	
	export class AppSettings {
	    thinkingDisabled: boolean;
	    searchDisabled: boolean;
	    searchUrl: string;
	    searchExe: string;
	    searchService: web.State;
	    embed: llm.EmbedStatus;
	    embedModelDir: string;
	
	    static createFrom(source: any = {}) {
	        return new AppSettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.thinkingDisabled = source["thinkingDisabled"];
	        this.searchDisabled = source["searchDisabled"];
	        this.searchUrl = source["searchUrl"];
	        this.searchExe = source["searchExe"];
	        this.searchService = this.convertValues(source["searchService"], web.State);
	        this.embed = this.convertValues(source["embed"], llm.EmbedStatus);
	        this.embedModelDir = source["embedModelDir"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace emotion {
	
	export class Bootstrap {
	
	
	    static createFrom(source: any = {}) {
	        return new Bootstrap(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}

}

export namespace llm {
	
	export class EmbedStatus {
	    backend: string;
	    ready: boolean;
	    dim: number;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new EmbedStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.backend = source["backend"];
	        this.ready = source["ready"];
	        this.dim = source["dim"];
	        this.detail = source["detail"];
	    }
	}

}

export namespace memory {
	
	export class ReembedResult {
	    Memories: number;
	    Chunks: number;
	    Rules: number;
	
	    static createFrom(source: any = {}) {
	        return new ReembedResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Memories = source["Memories"];
	        this.Chunks = source["Chunks"];
	        this.Rules = source["Rules"];
	    }
	}

}

export namespace persona {
	
	export class Candidate {
	    id: string;
	    personaId: string;
	    slot: string;
	    value: string;
	    evidence: string;
	    createdAt: number;
	    lastUsedAt: number;
	
	    static createFrom(source: any = {}) {
	        return new Candidate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.personaId = source["personaId"];
	        this.slot = source["slot"];
	        this.value = source["value"];
	        this.evidence = source["evidence"];
	        this.createdAt = source["createdAt"];
	        this.lastUsedAt = source["lastUsedAt"];
	    }
	}
	export class SlotSpec {
	    key: string;
	    label: string;
	    desc: string;
	    aliases: string[];
	    kind: string;
	    multi: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SlotSpec(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.desc = source["desc"];
	        this.aliases = source["aliases"];
	        this.kind = source["kind"];
	        this.multi = source["multi"];
	    }
	}
	export class Meta {
	    slots: SlotSpec[];
	    seedTextRunes: number;
	    ruleValueRunes: number;
	    injectBudgetRunes: number;
	    moodBudgetRunes: number;
	
	    static createFrom(source: any = {}) {
	        return new Meta(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slots = this.convertValues(source["slots"], SlotSpec);
	        this.seedTextRunes = source["seedTextRunes"];
	        this.ruleValueRunes = source["ruleValueRunes"];
	        this.injectBudgetRunes = source["injectBudgetRunes"];
	        this.moodBudgetRunes = source["moodBudgetRunes"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Persona {
	    id: string;
	    name: string;
	    seedText: string;
	    origin: string;
	    isBuiltin: boolean;
	    avatarPath: string;
	    createdAt: number;
	    updatedAt: number;
	
	    static createFrom(source: any = {}) {
	        return new Persona(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.seedText = source["seedText"];
	        this.origin = source["origin"];
	        this.isBuiltin = source["isBuiltin"];
	        this.avatarPath = source["avatarPath"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class PersonaChange {
	    id: string;
	    personaId: string;
	    ruleId: string;
	    action: string;
	    field: string;
	    oldValue: string;
	    newValue: string;
	    source: string;
	    evidence: string;
	    createdAt: number;
	
	    static createFrom(source: any = {}) {
	        return new PersonaChange(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.personaId = source["personaId"];
	        this.ruleId = source["ruleId"];
	        this.action = source["action"];
	        this.field = source["field"];
	        this.oldValue = source["oldValue"];
	        this.newValue = source["newValue"];
	        this.source = source["source"];
	        this.evidence = source["evidence"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class PersonaRule {
	    id: string;
	    personaId: string;
	    slot: string;
	    value: string;
	    source: string;
	    evidence: string;
	    tier: string;
	    kind: string;
	    priority: number;
	    enabled: boolean;
	    createdAt: number;
	    updatedAt: number;
	    downgradeAskedAt: number;
	    downgradeRefusedAt: number;
	
	    static createFrom(source: any = {}) {
	        return new PersonaRule(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.personaId = source["personaId"];
	        this.slot = source["slot"];
	        this.value = source["value"];
	        this.source = source["source"];
	        this.evidence = source["evidence"];
	        this.tier = source["tier"];
	        this.kind = source["kind"];
	        this.priority = source["priority"];
	        this.enabled = source["enabled"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	        this.downgradeAskedAt = source["downgradeAskedAt"];
	        this.downgradeRefusedAt = source["downgradeRefusedAt"];
	    }
	}
	
	export class Snapshot {
	    personas: Persona[];
	    activeId: string;
	    rules: PersonaRule[];
	    recentChanges: PersonaChange[];
	    storageReady: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Snapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.personas = this.convertValues(source["personas"], Persona);
	        this.activeId = source["activeId"];
	        this.rules = this.convertValues(source["rules"], PersonaRule);
	        this.recentChanges = this.convertValues(source["recentChanges"], PersonaChange);
	        this.storageReady = source["storageReady"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace ui {
	
	export class ContextStat {
	    persona: number;
	    history: number;
	    recall: number;
	    prompt: number;
	    total: number;
	    recallFacts: number;
	    recallChunks: number;
	    recallRules: number;
	    capacity: number;
	    messages: number;
	    messageLimit: number;
	
	    static createFrom(source: any = {}) {
	        return new ContextStat(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.persona = source["persona"];
	        this.history = source["history"];
	        this.recall = source["recall"];
	        this.prompt = source["prompt"];
	        this.total = source["total"];
	        this.recallFacts = source["recallFacts"];
	        this.recallChunks = source["recallChunks"];
	        this.recallRules = source["recallRules"];
	        this.capacity = source["capacity"];
	        this.messages = source["messages"];
	        this.messageLimit = source["messageLimit"];
	    }
	}
	export class HistoryItem {
	    id: string;
	    role: string;
	    text: string;
	    at: number;
	    status: string;
	
	    static createFrom(source: any = {}) {
	        return new HistoryItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.role = source["role"];
	        this.text = source["text"];
	        this.at = source["at"];
	        this.status = source["status"];
	    }
	}
	export class HistorySession {
	    id: string;
	    title: string;
	    startedAt: number;
	    endedAt: number;
	
	    static createFrom(source: any = {}) {
	        return new HistorySession(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.startedAt = source["startedAt"];
	        this.endedAt = source["endedAt"];
	    }
	}
	export class MemoryItem {
	    id: string;
	    content: string;
	    kind: string;
	    private: boolean;
	    createdAt: number;
	
	    static createFrom(source: any = {}) {
	        return new MemoryItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.content = source["content"];
	        this.kind = source["kind"];
	        this.private = source["private"];
	        this.createdAt = source["createdAt"];
	    }
	}

}

export namespace web {
	
	export class State {
	    running: boolean;
	    managed: boolean;
	    exePath: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new State(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.running = source["running"];
	        this.managed = source["managed"];
	        this.exePath = source["exePath"];
	        this.message = source["message"];
	    }
	}

}


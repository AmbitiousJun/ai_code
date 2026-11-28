protocol HIDFeatureIO {
    func setFeature(_ bytes: [UInt8]) throws
    func getFeature(id: UInt8, length: Int) throws -> [UInt8]
}

struct BoardOption: Identifiable, Equatable {
    let id: Int
    let title: String
}

struct BoardSetting: Identifiable, Equatable {
    let id: String
    let title: String
    let detail: String
    let value: Int
    let displayValue: String
    let options: [BoardOption]
}

struct BoardSnapshot {
    let settings: [BoardSetting]
    let details: [String]
}
